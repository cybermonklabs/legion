import Cores.Workflow.SettleAttest
import Cores.Workflow.SettleKeeps
import Cores.Workflow.AcceptedMark

/-!
# The owner's sign-off (INFRA-6532 S4)

Written in the copy first, before the Go. Today the workflow core moves a task on its owner's sign-off only through
the settle of the attestations of an attesting plan (`settleAttestations`, attest.go:821-873), and the engine decides
every other plan's sign-off (`workflow/engine.go:3764-3851`: `signOff`, then `transition` on `TriggerSignOff`). This
module states the rule that makes the core decide it on every plan, `settleSignOffs` of [Step.lean](Step.lean), the
second pass of a `Settle`:

- Where the tree does not linger, and none of the three holds on the issue's acceptance holds (`AcceptanceHeld`,
  doc.go:646-647: Beneath, Resting, OpenChildren), each task that stands signed off at its owner's acceptance
  (`SignedOff`: running there with no wait, the acceptance's row completed, which is how the loader presents the
  owner's sign-off, `corerun/workflowcore/load.go:458-475`; an acceptance that is the task's first step too) moves, in
  task order, from the
  stepping the task before it left (`SignOffOne`). The move first records the task's pass as every move on records it
  (`passAttested`: on a plan that attests, the passed and joined heads, then the merge's gate where the line merges and
  the acceptance is its last step; on any other plan, nothing). Where the gate holds it, the task waits for its
  attestation at the acceptance and its acceptance's run ends; the attestation settle moves it once the gate opens.
  Otherwise it moves on: to the place after its own, entered as a move enters it, not moved back, or done past its
  line's last place (`SettleAttest.MovesFrom`); carrying the report of the step it accepted, none where the acceptance
  is the task's first step (`Accepted`, Go's `acceptedReport`); its acceptance's run ended passed (`AcceptanceEnd`); with
  no phase-finished notice (the engine's `noticeFor` tells none of a sign-off, engine.go:4802-4803); and the start of
  the step it enters names the place of the step it accepted (`markAccepted`, LEGION, 2026-12-18 00:59Z and 01:16Z).
- A hold refuses every sign-off, as the engine's `signOffRefusal` refuses it (engine.go:3951-3958): nothing moves.
  A task anywhere else (another place, held, waiting for its children, done, waiting) is left: the sign-off of a place
  is read only while its task stands there.

`signOffs_settled` proves the copy meets the rule for every stepping whose tasks' ids are distinct; `signOffs_unique`
and `signOffs_is_the_copy` show the rule fixes the pass's output, so a planted pass is refuted by one stepping where it
differs from the copy. `signed_place_left` is the rule's "exactly once": a task the pass moves stands, after the
whole pass, no longer at the acceptance whose sign-off moved it, or waits there for its attestation, so a repeat of
that sign-off reads nothing. `signOffOne_held` is the held move: the task waits for its attestation at the acceptance.
-/

namespace Workflow

namespace SignOffRules

open SettleFrame SettleAttest

/-! ## The rule -/

/-- doc.go:646-647: one of the three holds on the issue's acceptance holds it: an issue beneath it still in the
workflow (Beneath), a root that rests on its approval (Resting), an open Dispatch child (OpenChildren). -/
def AcceptanceHeld (s : State) : Prop := s.beneath ≠ [] ∨ s.resting ≠ [] ∨ s.openChildren ≠ []

/-- `T` stands signed off at its owner's acceptance: running at a place of its line whose step is the acceptance, with
no wait, and the acceptance's row completed (the owner's sign-off). Go's `SignedOff` (`core/workflow/settle.go`): an
acceptance that is the task's first step is signed off too. -/
def SignedOff (s : State) (T : Task) : Prop :=
  (stepAt T T.«at»).2 = true ∧ T.state = TaskRunning ∧ T.wait = "" ∧ (stepAt T T.«at»).1.phase = Accepting ∧
    (rowAt s.rows T.id T.«at» (stepAt T T.«at»).1.role).completed ≠ 0

instance (s : State) (T : Task) : Decidable (SignedOff s T) := by unfold SignedOff; infer_instance

/-- The report the sign-off of `T`'s acceptance hands on: the report of the step before it, the step the owner
accepted: that step's row's Version, Role, Session, Commit as Head, Verdict, Summary and Report as Body, under its
phase's handoff word where the step's role writes that record; none where the acceptance is `T`'s first step (Go's
`acceptedReport`). -/
def Accepted (s : State) (T : Task) : Handoff :=
  let step := (stepAt T (T.«at» - 1)).1
  let row := rowAt s.rows T.id (T.«at» - 1) step.role
  if (stepAt T (T.«at» - 1)).2 = true then
    { word := if (handoffOf step.phase).2 = step.role then (handoffOf step.phase).1 else "",
      version := row.version, role := row.role, session := row.session, head := row.commit, verdict := row.verdict,
      summary := row.summary, body := row.report }
  else default

/-- The run the move ends, as every move names the run it leaves (`endingOf`): the acceptance's task, place and role,
its row's claim, record and commit, and the entry of its run. `MovesFrom` ends it passed. -/
def AcceptanceEnd (s : State) (T : Task) : StepRecord :=
  let role := (stepAt T T.«at»).1.role
  (endingOf s T Accepting (rowAt s.rows T.id T.«at» role) (entryRun s.runs T.id T.«at» role).1).2

/-- One task's sign-off, the task at index `k` of `X`, giving `Y`: where it stands signed off, its move first records
its pass (`passAttested`). Where the merge's gate holds it, `Y` is the stepping the pass leaves, the task waiting for
its attestation, with the acceptance's run ended (`AcceptanceEnd`, passed). Otherwise it moves on from the stepping the
pass leaves (`MovesFrom`) carrying the accepted step's report (`Accepted`), with no notice of the move, its
acceptance's run ended, at `X`'s time, and each start of it the move emits, the `owe_task` of the step it enters or
the `await_agent` that holds it for a busy agent, names the place of the step it accepted, the place before its
acceptance (`markAccepted` from `X`'s effects on). A task that does not stand signed off is left: `Y` is `X`. -/
def SignOffOne (k : Nat) (X Y : Stepping) : Prop :=
  (SignedOff X.s (X.s.tasks.getD k default) →
    ((passAttested X k).1 = false → Y.«at» = X.«at» ∧ ∃ effs,
      MovesFrom X.s (passAttested X k).2 k (Accepted X.s (X.s.tasks.getD k default)) default
        (AcceptanceEnd X.s (X.s.tasks.getD k default)) Y.s effs ∧
      Y.effects = markAccepted effs X.effects.length (X.s.tasks.getD k default).id
        ((X.s.tasks.getD k default).«at» - 1)) ∧
    ((passAttested X k).1 = true →
      Y = (emit (passAttested X k).2 (endStepOf (workedEnd (AcceptanceEnd X.s (X.s.tasks.getD k default))))).2)) ∧
  (¬ SignedOff X.s (X.s.tasks.getD k default) → Y = X)

/-- S4's rule, the sign-off pass of a `Settle` from `st` to `out`: where the tree lingers or a hold on the acceptance
holds, `out` is `st` (a hold refuses every sign-off); otherwise each task, in task order, signs off by `SignOffOne`
from the stepping the task before it left; then, on a plan that attests where the loop moved a task, the attestation
settle again of each task the loop moved (`resettleMoved`), on the state the loop left: the pass records the accepted
step's head as the task's joined head, which can leave a task that implements nothing with a join that is no longer
current, and that task is joined again in the same pass (Go's `settleSignOffs`, `core/workflow/settle.go`). -/
def SignOffsSettled (st out : Stepping) : Prop :=
  ((st.s.lingers = true ∨ AcceptanceHeld st.s) → out = st) ∧
  (st.s.lingers = false → ¬ AcceptanceHeld st.s →
    ∃ X : Nat → Stepping, X 0 = st ∧
      (∀ k < st.s.tasks.length, SignOffOne k (X k) (X (k + 1))) ∧
      (((X st.s.tasks.length).s.attests = false ∨ signOffMoved st = []) → out = X st.s.tasks.length) ∧
      ((X st.s.tasks.length).s.attests = true → signOffMoved st ≠ [] →
        out = resettleMoved (X st.s.tasks.length).s (signOffMoved st) (X st.s.tasks.length)))

/-- The rule over a pass `p`, at every stepping whose tasks' ids are distinct (the input contract `settle_moves`
takes: the step finds a task by its id). -/
def SignOffsFor (p : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → SignOffsSettled st (p st)

/-! ## The copy's reading of the rule -/

theorem signOffHeld_iff (s : State) : signOffHeld s = true ↔ AcceptanceHeld s := by
  unfold signOffHeld acceptanceHoldOf AcceptanceHeld
  by_cases h1 : s.beneath = [] <;> by_cases h2 : s.resting = [] <;> by_cases h3 : s.openChildren = [] <;>
    simp [h1, h2, h3]

theorem signedOff_iff (s : State) (T : Task) : signedOff s T = true ↔ SignedOff s T := by
  unfold signedOff SignedOff
  generalize stepAt T T.«at» = p
  obtain ⟨step, ok⟩ := p
  simp only [Bool.and_eq_true, beq_iff_eq, bne_iff_ne, ne_eq]
  constructor
  · rintro ⟨⟨⟨⟨h1, h2⟩, h3⟩, h4⟩, h6⟩
    exact ⟨h1, h2, h3, h4, h6⟩
  · rintro ⟨h1, h2, h3, h4, h6⟩
    exact ⟨⟨⟨⟨h1, h2⟩, h3⟩, h4⟩, h6⟩

theorem acceptedReport_eq (s : State) (T : Task) : acceptedReport s T = Accepted s T := by
  unfold acceptedReport Accepted
  dsimp only
  generalize stepAt T (T.«at» - 1) = q
  obtain ⟨step, before⟩ := q
  cases before
  · rfl
  · dsimp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    generalize handoffOf step.phase = p
    obtain ⟨word, writer⟩ := p
    by_cases h : writer = step.role
    · simp [h]
    · simp [h]

/-- A move on of a task with no wait that the merge's gate holds: the stepping the pass leaves, then the end of the
run the move names (`moveOn`'s held branch for a task that did not wait). -/
theorem moveOn_held_idle (x : Stepping) (j : Nat) (c : Handoff) (e : Notice) (w : StepRecord)
    (hb : (passAttested x j).1 = true) (hw : (x.s.tasks.getD j default).wait = "") :
    moveOn x j c e w = (emit (passAttested x j).2 (endStepOf (workedEnd w))).2 := by
  have hwt : ((x.s.tasks.getD j default).wait == WaitAttestation) = false := by rw [hw]; rfl
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  rw [hwt]
  generalize passAttested x j = p at hb ⊢
  obtain ⟨held, B⟩ := p
  dsimp only at hb ⊢
  subst hb
  simp [endStepOf, workedEnd]

/-! ## The copy meets the rule -/

/-- The pass after the tasks before `k`: a chain of sign-offs from `st`, keeping every task's id and the time. -/
def SoFar (st : Stepping) (k : Nat) (b : Stepping) : Prop :=
  ∃ X : Nat → Stepping, X 0 = st ∧ X k = b ∧ (∀ j < k, SignOffOne j (X j) (X (j + 1))) ∧
    b.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧ b.«at» = st.«at»

theorem SoFar.extend {st b b' : Stepping} {k : Nat} (h : SoFar st k b) (hR : SignOffOne k b b')
    (hI : b'.s.tasks.map (·.id) = b.s.tasks.map (·.id)) (hA : b'.«at» = b.«at») : SoFar st (k + 1) b' := by
  obtain ⟨X, h0, hk, hX, hIb, hAb⟩ := h
  refine ⟨fun j => if j ≤ k then X j else b', by simp [h0], by simp only [show ¬ k + 1 ≤ k by omega, ↓reduceIte],
    fun j hj => ?_, hI.trans hIb, hA.trans hAb⟩
  by_cases hjk : j < k
  · simp only [Nat.le_of_lt hjk, ↓reduceIte, show j + 1 ≤ k by omega]
    exact hX j hjk
  · have hj' : j = k := by omega
    subst hj'
    simp only [Nat.le_refl, ↓reduceIte, show ¬ j + 1 ≤ j by omega]
    rw [hk]
    exact hR

/-- The copy's sign-off of the task at index `k` of `b`: its move, the sign-off's move from the acceptance
(`acceptedMove`), which marks the accepted place on the starts the move emits. -/
def signOffAt (b : Stepping) (k : Nat) : Stepping :=
  let t := b.s.tasks.getD k default
  let role := (stepAt t t.«at»).1.role
  acceptedMove (stepAt t t.«at»).1.phase t b.effects.length (moveOn b k (acceptedReport b.s t) default
    (endingOf b.s t Accepting (rowAt b.s.rows t.id t.«at» role) (entryRun b.s.runs t.id t.«at» role).1).2)

/-- The copy's sign-off of a task signed off is the mark of the accepted place on its move. -/
theorem signOffAt_eq {b : Stepping} {k : Nat} (hs : SignedOff b.s (b.s.tasks.getD k default)) :
    signOffAt b k = acceptedMove Accepting (b.s.tasks.getD k default) b.effects.length
      (moveOn b k (Accepted b.s (b.s.tasks.getD k default)) default
        (AcceptanceEnd b.s (b.s.tasks.getD k default))) := by
  unfold signOffAt AcceptanceEnd
  dsimp only
  rw [hs.2.2.2.1, acceptedReport_eq]

/-- A move the merge's gate holds, then a run's end, emits no start: the gate's tells and reads, the withdrawals of the
wait for attestation, then the run's end. -/
theorem held_quiet {X : Stepping} {k : Nat} (hk : k < X.s.tasks.length) (hb : (passAttested X k).1 = true)
    {E : Effect} (hE : E.kind = EffectEndStep) :
    ∃ l, (emit (passAttested X k).2 E).2.effects = X.effects ++ l ∧
      ∀ f ∈ l, f.kind ≠ EffectOweTask ∧ f.kind ≠ EffectAwaitAgent := by
  obtain ⟨M, ⟨-, -, -, -, -, l1, hl1, hk1⟩, hP, -⟩ := passAttested_held hk hb
  obtain ⟨moots, hm, ⟨-, -, hk2⟩, -⟩ := waitAttestation_withdraws M k
  refine ⟨l1 ++ moots ++ [{ E with id := (passAttested X k).2.s.lastEffect + 1 }], ?_, ?_⟩
  · rw [emit_eq]
    dsimp only
    rw [hP, hm, hl1]
    simp only [List.append_assoc]
  · intro f hf
    rcases List.mem_append.mp hf with h | h
    · rcases List.mem_append.mp h with h | h
      · rcases hk1 f h with hf | hf <;> rw [hf] <;> decide
      · rw [(hk2 f h).1]; decide
    · rw [List.mem_singleton.mp h]
      show E.kind ≠ EffectOweTask ∧ E.kind ≠ EffectAwaitAgent
      rw [hE]
      decide

/-- A sign-off the merge's gate holds: the stepping the pass leaves, then the acceptance's run ended. It emits no start
(`held_quiet`), so the mark of the accepted place leaves it. -/
theorem signOffAt_held {b : Stepping} {k : Nat} (hk : k < b.s.tasks.length)
    (hs : SignedOff b.s (b.s.tasks.getD k default)) (hb : (passAttested b k).1 = true) :
    signOffAt b k =
      (emit (passAttested b k).2 (endStepOf (workedEnd (AcceptanceEnd b.s (b.s.tasks.getD k default))))).2 := by
  rw [signOffAt_eq hs, moveOn_held_idle b k _ _ _ hb hs.2.2.1, acceptedMove_eq]
  obtain ⟨l, he, hq⟩ := held_quiet (E := endStepOf (workedEnd (AcceptanceEnd b.s (b.s.tasks.getD k default)))) hk hb
    rfl
  rw [he, acceptedEffects_quiet _ _ _ _ hq, ← he]

theorem signOffAt_one {b : Stepping} {k : Nat} (hk : k < b.s.tasks.length) (hN : (b.s.tasks.map (·.id)).Nodup)
    (hs : SignedOff b.s (b.s.tasks.getD k default)) :
    SignOffOne k b (signOffAt b k) ∧ (signOffAt b k).s.tasks.map (·.id) = b.s.tasks.map (·.id) ∧
      (signOffAt b k).«at» = b.«at» := by
  have hAt : (signOffAt b k).«at» = b.«at» := by
    rw [signOffAt_eq hs, acceptedMove_at]
    exact (SettleKeeps.Kept.moveOn (SettleKeeps.Kept.refl b)).1
  have hI : (signOffAt b k).s.tasks.map (·.id) = b.s.tasks.map (·.id) := by
    rw [signOffAt_eq hs, acceptedMove_s]
    exact (moveOn_frame b k _ _ _ hk hN).1.1.2.2.1
  refine ⟨⟨fun _ => ⟨fun hp => ⟨hAt, ?_⟩, fun hp => signOffAt_held hk hs hp⟩, fun hn => absurd hs hn⟩, hI, hAt⟩
  rw [signOffAt_eq hs, acceptedMove_accepting rfl]
  exact ⟨_, moveOn_moves b k _ default _ (s := b.s) (passAttested_attests b k) hk hN hp, rfl⟩

/-- Where the tree does not linger and no hold holds, the copy's pass is the chain of sign-offs over every task,
keeping every task's id and the time. -/
theorem signOffs_soFar (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (hl : st.s.lingers = false)
    (hh : ¬ AcceptanceHeld st.s) : SoFar st st.s.tasks.length (signOffLoop st) := by
  have hh' : signOffHeld st.s = false := by
    cases hc : signOffHeld st.s
    · rfl
    · exact absurd ((signOffHeld_iff st.s).mp hc) hh
  unfold signOffLoop signOffWalk
  simp only [hl, hh', Bool.or_false, Bool.false_eq_true, ↓reduceIte, Std.Legacy.Range.forIn_eq_forIn_range',
    Id.run_bind, Id.run_pure]
  have hr : (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
      [0:st.s.tasks.length].step).length = st.s.tasks.length := by simp [Std.Legacy.Range.size]
  refine SignOffResettle.forIn_pos_of (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
      [0:st.s.tasks.length].step) ((st, []) : Stepping × List String) _
    (fun n (r : Stepping × List String) => SoFar st n r.1) (fun r => SoFar st st.s.tasks.length r.1)
    ⟨fun _ => st, rfl, rfl, fun _ h => absurd h (Nat.not_lt_zero _), rfl, rfl⟩ ?_ (fun r hb => by
      rw [hr] at hb; exact hb)
  intro k hk r hb
  have hk' : k < st.s.tasks.length := by rw [← hr]; exact hk
  have hel : (List.range' [0:st.s.tasks.length].start [0:st.s.tasks.length].size
      [0:st.s.tasks.length].step).getD k default = k := by
    rw [SignOffResettle.getD_range' hk]
    simp
  rw [hel]
  have hbl : k < r.1.s.tasks.length := by
    obtain ⟨-, -, -, -, hI, -⟩ := hb
    rw [SettleFrame.length_of_ids hI]; exact hk'
  have hbN : (r.1.s.tasks.map (·.id)).Nodup := by
    obtain ⟨-, -, -, -, hI, -⟩ := hb
    rw [hI]; exact hN
  try dsimp only
  by_cases hs : SignedOff r.1.s (r.1.s.tasks.getD k default)
  · have hs' : signedOff r.1.s (r.1.s.tasks.getD k default) = true := (signedOff_iff _ _).mpr hs
    obtain ⟨hR, hI, hA⟩ := signOffAt_one hbl hbN hs
    refine ⟨((signOffAt r.1 k, r.2 ++ [(r.1.s.tasks.getD k default).id]) : Stepping × List String), ?_,
      hb.extend hR hI hA⟩
    simp only [hs', Bool.not_true, Bool.false_eq_true, ↓reduceIte]
    rfl
  · have hs' : signedOff r.1.s (r.1.s.tasks.getD k default) = false := by
      cases hc : signedOff r.1.s (r.1.s.tasks.getD k default)
      · rfl
      · exact absurd ((signedOff_iff _ _).mp hc) hs
    refine ⟨r, ?_, hb.extend ⟨fun h => absurd h hs, fun _ => rfl⟩ rfl rfl⟩
    simp only [hs', Bool.not_false, ↓reduceIte]

/-- Where the tree lingers or a hold holds, the copy's pass changes nothing. -/
theorem signOffs_idle (st : Stepping) (h : st.s.lingers = true ∨ AcceptanceHeld st.s) : settleSignOffs st = st := by
  have hg : (st.s.lingers || signOffHeld st.s) = true := by
    rcases h with h | h
    · simp [h]
    · simp [(signOffHeld_iff st.s).mpr h]
  exact SignOffResettle.settleSignOffs_idle st hg

/-- The copy's sign-off pass meets the rule, at every stepping whose tasks' ids are distinct. -/
theorem signOffs_settled (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    SignOffsSettled st (settleSignOffs st) := by
  refine ⟨fun h => signOffs_idle st h, fun hl hh => ?_⟩
  obtain ⟨X, h0, hX, hR, -, -⟩ := signOffs_soFar st hN hl hh
  refine ⟨X, h0, hR, fun hc => ?_, fun hA hM => ?_⟩
  · rw [hX]
    show settleSignOffs st = signOffLoop st
    unfold settleSignOffs
    rcases hc with hc | hc
    · rw [hX] at hc
      simp [hc]
    · simp [hc]
  · rw [hX] at hA ⊢
    show settleSignOffs st = resettleMoved (signOffLoop st).s (signOffMoved st) (signOffLoop st)
    unfold settleSignOffs
    have hc : (!(signOffLoop st).s.attests || (signOffMoved st).isEmpty) = false := by
      simp only [hA, Bool.not_true, Bool.false_or, List.isEmpty_eq_false_iff_exists_mem]
      rcases List.exists_mem_of_ne_nil _ hM with ⟨x, hx⟩
      exact ⟨x, hx⟩
    simp [hc]

/-- The copy's sign-off pass keeps every task's id and the time. -/
theorem signOffs_frame (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    (settleSignOffs st).s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧ (settleSignOffs st).«at» = st.«at» := by
  by_cases h : st.s.lingers = true ∨ AcceptanceHeld st.s
  · rw [signOffs_idle st h]
    exact ⟨rfl, rfl⟩
  · simp only [not_or, Bool.not_eq_true] at h
    obtain ⟨-, -, -, -, hI, hA⟩ := signOffs_soFar st hN h.1 h.2
    refine SignOffResettle.settleSignOffs_induct
      (fun b => b.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧ b.«at» = st.«at») st hN ⟨hI, hA⟩ ?_
    intro _ hNl hMl
    refine SignOffResettle.resettleMoved_induct
      (fun b => b.s.tasks.map (·.id) = st.s.tasks.map (·.id) ∧ b.«at» = st.«at») (signOffLoop st) ?_ ?_ hNl hMl
      ⟨hI, hA⟩
    · intro b ti hb _ _
      exact ⟨((SettleFrame.rejoin_frame b ti).1.1.2.2.1).trans hb.1,
        ((SettleKeeps.Kept.rejoinAttester (SettleKeeps.Kept.refl b)).1).trans hb.2⟩
    · intro b ti c nt w t hb hlt _ _ _ _ _ _ _
      refine ⟨?_, ?_⟩
      · rw [acceptedMove_s]
        exact ((SettleFrame.moveOn_frame b ti c nt w hlt (by rw [hb.1]; exact hN)).1.1.2.2.1).trans hb.1
      · rw [acceptedMove_at]
        exact ((SettleKeeps.Kept.moveOn (SettleKeeps.Kept.refl b)).1).trans hb.2

/-- The copy's sign-off pass meets the rule. -/
theorem signOffsFor_copy : SignOffsFor settleSignOffs := fun st hN => signOffs_settled st hN

/-! ## The rule fixes the output -/

theorem signOffOne_unique {k : Nat} {X Y Z : Stepping} (h1 : SignOffOne k X Y) (h2 : SignOffOne k X Z) : Y = Z := by
  by_cases hs : SignedOff X.s (X.s.tasks.getD k default)
  · cases hp : (passAttested X k).1
    · obtain ⟨a1, e1, m1, f1⟩ := (h1.1 hs).1 hp
      obtain ⟨a2, e2, m2, f2⟩ := (h2.1 hs).1 hp
      obtain ⟨es, ee⟩ := movesFrom_unique m1 m2
      subst ee
      exact stepping_eq es (f1.trans f2.symm) (a1.trans a2.symm)
    · rw [(h1.1 hs).2 hp, (h2.1 hs).2 hp]
  · rw [h1.2 hs, h2.2 hs]

/-- The rule fixes the pass's output. -/
theorem signOffs_unique {st out out' : Stepping} (h1 : SignOffsSettled st out) (h2 : SignOffsSettled st out') :
    out = out' := by
  by_cases hg : st.s.lingers = true ∨ AcceptanceHeld st.s
  · rw [h1.1 hg, h2.1 hg]
  · simp only [not_or, Bool.not_eq_true] at hg
    obtain ⟨X, hX0, hXn, hXe, hXr⟩ := h1.2 hg.1 hg.2
    obtain ⟨Y, hY0, hYn, hYe, hYr⟩ := h2.2 hg.1 hg.2
    have key : ∀ k, k ≤ st.s.tasks.length → X k = Y k := by
      intro k
      induction k with
      | zero => intro _; rw [hX0, hY0]
      | succ k ih =>
        intro hk
        have hXY := ih (by omega)
        have h' := hYn k (by omega)
        rw [← hXY] at h'
        exact signOffOne_unique (hXn k (by omega)) h'
    have hXY := key _ (Nat.le_refl _)
    by_cases hc : (X st.s.tasks.length).s.attests = false ∨ signOffMoved st = []
    · rw [hXe hc, hYe (by rw [← hXY]; exact hc), hXY]
    · simp only [not_or, Bool.not_eq_false] at hc
      rw [hXr hc.1 hc.2, hYr (by rw [← hXY]; exact hc.1) hc.2, hXY]

/-- Where the tasks' ids are distinct, an output in the rule's relation is the copy's sign-off pass. -/
theorem signOffs_is_the_copy {st out : Stepping} (hN : (st.s.tasks.map (·.id)).Nodup) (h : SignOffsSettled st out) :
    out = settleSignOffs st :=
  signOffs_unique h (signOffs_settled st hN)

/-- A pass that differs from the copy at one stepping whose tasks' ids are distinct fails the rule. -/
theorem refutes_of_differs {p : Stepping → Stepping} (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup)
    (hd : p st ≠ settleSignOffs st) : ¬ SignOffsFor p :=
  fun h => hd (signOffs_is_the_copy hN (h st hN))

/-! ## Exactly once -/

/-- An entry leaves the entered task at the place it enters. -/
theorem entry_at {B : Stepping} {i : Nat} {T' : Task} {mb : Bool} {c : Handoff} {reason : String}
    {ended : Notice} {suffix : List Effect} {s' : State} {effs : List Effect} (hi : i < B.s.tasks.length)
    (h : Entry B i T' mb c reason ended suffix s' effs) : (s'.tasks.getD i default).«at» = T'.«at» := by
  have hout : ∀ {next : State} {last : Core.EffectID} {ra : List AgentOccupant} {pre suf : List Effect} (X : Task),
      EntryOutput next last ra pre suf s' effs → next.tasks = B.s.tasks.set i X → X.«at» = T'.«at» →
        (s'.tasks.getD i default).«at» = T'.«at» :=
    fun {next _ _ _ _} X ho ht hX => by
      rw [ho.1]
      show (next.tasks.getD i default).«at» = T'.«at»
      rw [ht, getD_set_self hi]
      exact hX
  unfold Entry at h
  dsimp only at h
  obtain ⟨h1, h2, h3, h4, h5, h6, h7⟩ := h
  cases hh : (retroHoldOf B.s T').2
  · cases hc : childrenHold B T' ended.phase
    · by_cases ha : (stepAt T' T'.«at»).1.phase = Accepting
      · exact hout _ (h3 hh hc ha) rfl rfl
      · refine by_prop (h4 hh hc ha)
          (fun hb => And.intro (h5 hh hc ha hb) (And.intro (h6 hh hc ha hb) (h7 hh hc ha hb)))
          (fun ho => hout _ ho rfl (by first | rfl | (split <;> rfl) | (dsimp only; split <;> rfl))) (fun hr => ?_)
        obtain ⟨i5, i6, i7⟩ := hr
        refine by_bool i5 (fun ht => And.intro (i6 ht) (i7 ht))
          (fun ho => hout _ ho rfl (by first | rfl | (split <;> rfl) | (dsimp only; split <;> rfl))) (fun hr => ?_)
        obtain ⟨j6, j7⟩ := hr
        exact by_bool j6 j7 (fun ho => hout _ ho rfl (by first | rfl | (split <;> rfl) | (dsimp only; split <;> rfl)))
          (fun ho => hout _ ho rfl (by first | rfl | (split <;> rfl) | (dsimp only; split <;> rfl)))
    · exact hout _ (h2 hh hc) rfl rfl
  · exact hout _ (h1 hh) rfl rfl

/-- **The sign-off's move of a task with no wait leaves it waiting for its attestation only where the merge's gate
held it**, and then at the place it stood at, with its line kept (`WaitsFrame.moveOn_wait`). -/
theorem signOffOne_held_of_wait {k : Nat} {X Y : Stepping} (hk : k < X.s.tasks.length)
    (hN : (X.s.tasks.map (·.id)).Nodup) (h : SignOffOne k X Y)
    (hs : SignedOff X.s (X.s.tasks.getD k default))
    (hrun : (Y.s.tasks.getD k default).state = TaskRunning)
    (hw : (Y.s.tasks.getD k default).wait = WaitAttestation) :
    (Y.s.tasks.getD k default).«at» = (X.s.tasks.getD k default).«at» ∧
      (Y.s.tasks.getD k default).line = (X.s.tasks.getD k default).line := by
  cases hp : (passAttested X k).1
  · exfalso
    obtain ⟨-, effs, hM, hE⟩ := (h.1 hs).1 hp
    have hmv : Y.s = (moveOn X k (Accepted X.s (X.s.tasks.getD k default)) default
        (AcceptanceEnd X.s (X.s.tasks.getD k default))).s :=
      (movesFrom_unique hM (moveOn_moves X k _ default _ (passAttested_attests X k) hk hN hp)).1
    rw [hmv] at hw hrun
    exact absurd (WaitsFrame.moveOn_wait hk hN hs.2.2.1 hrun hw) (by simp [hp])
  · rw [(h.1 hs).2 hp]
    exact ⟨C5Reach.passAttested_at X k hk, C5Reach.passAttested_line X k hk⟩

/-- `x + 1` is never `x`, overflow or not. -/
theorem succ_ne_self (x : Int64) : x + 1 ≠ x := by
  intro h
  have h2 : (1 + x) - x = x - x := by rw [Int64.add_comm, h]
  rw [Int64.add_sub_cancel, Int64.sub_self] at h2
  exact absurd h2 (by decide)

/-- The task a sign-off moves no longer stands at the acceptance whose sign-off moved it: it stands at the place after,
or it is done or passed, which is not running; or, where the merge's gate holds it, it waits there for its
attestation. -/
theorem signOffOne_leaves {k : Nat} {X Y : Stepping} (hk : k < X.s.tasks.length) (h : SignOffOne k X Y)
    (hs : SignedOff X.s (X.s.tasks.getD k default)) :
    (Y.s.tasks.getD k default).«at» ≠ (X.s.tasks.getD k default).«at» ∨
      (Y.s.tasks.getD k default).state ≠ TaskRunning ∨ (Y.s.tasks.getD k default).wait = WaitAttestation := by
  cases hp : (passAttested X k).1
  · obtain ⟨-, _, hM, -⟩ := (h.1 hs).1 hp
    have hPl : k < (passAttested X k).2.s.tasks.length := by
      rw [length_of_ids (passAttested_frame X k).1.1.2.2.1]; exact hk
    unfold MovesFrom at hM
    dsimp only at hM
    by_cases hl : ((passAttested X k).2.s.tasks.getD k default).«at» + 1 >
        Int64.ofNat ((passAttested X k).2.s.tasks.getD k default).line.length
    · right; left
      rw [(hM.1 hl).1]
      show (((passAttested X k).2.s.tasks.set k { (passAttested X k).2.s.tasks.getD k default with
        state := doneState X.s ((passAttested X k).2.s.tasks.getD k default) }).getD k default).state ≠ TaskRunning
      rw [getD_set_self hPl]
      show doneState X.s ((passAttested X k).2.s.tasks.getD k default) ≠ TaskRunning
      unfold doneState
      split <;> decide
    · left
      rw [entry_at (by exact hPl) (hM.2 hl)]
      show ((passAttested X k).2.s.tasks.getD k default).«at» + 1 ≠ (X.s.tasks.getD k default).«at»
      rw [C5Reach.passAttested_at X k hk]
      exact succ_ne_self _
  · right; right
    rw [(h.1 hs).2 hp]
    exact ((passAttested_frame X k).2 hp hk).1

/-- The held move: on a plan that attests, a sign-off the merge's gate holds leaves its task at the acceptance, waiting
for its attestation; the attestation settle moves it once the gate opens. -/
theorem signOffOne_held {k : Nat} {X Y : Stepping} (hk : k < X.s.tasks.length) (h : SignOffOne k X Y)
    (hs : SignedOff X.s (X.s.tasks.getD k default)) (hb : (passAttested X k).1 = true) :
    (Y.s.tasks.getD k default).«at» = (X.s.tasks.getD k default).«at» ∧
      (Y.s.tasks.getD k default).wait = WaitAttestation := by
  rw [(h.1 hs).2 hb]
  exact ⟨C5Reach.passAttested_at X k hk, ((passAttested_frame X k).2 hb hk).1⟩

/-- One task's sign-off leaves every other task, or makes it done from passed (the gate's rounds), and the count of
tasks. -/
theorem signOffOne_frame {k : Nat} {X Y : Stepping} (h : SignOffOne k X Y) :
    (∀ j, j ≠ k → DoneOrSame (X.s.tasks.getD j default) (Y.s.tasks.getD j default)) ∧
      Y.s.tasks.length = X.s.tasks.length := by
  have hF := (passAttested_frame X k).1
  have hPL : (passAttested X k).2.s.tasks.length = X.s.tasks.length := length_of_ids hF.1.2.2.1
  by_cases hs : SignedOff X.s (X.s.tasks.getD k default)
  · cases hp : (passAttested X k).1
    · obtain ⟨-, _, hM, -⟩ := (h.1 hs).1 hp
      refine ⟨fun j hj => by rw [movesFrom_other hM hj]; exact hF.2 j hj, ?_⟩
      unfold MovesFrom at hM
      dsimp only at hM
      by_cases hl : ((passAttested X k).2.s.tasks.getD k default).«at» + 1 >
          Int64.ofNat ((passAttested X k).2.s.tasks.getD k default).line.length
      · rw [(hM.1 hl).1]
        exact List.length_set.trans hPL
      · obtain ⟨T, hT⟩ := entry_tasks (hM.2 hl)
        rw [hT]
        exact List.length_set.trans hPL
    · rw [(h.1 hs).2 hp]
      exact ⟨fun j hj => hF.2 j hj, hPL⟩
  · rw [h.2 hs]
    exact ⟨fun _ _ => DoneOrSame.refl _, rfl⟩

/-- Exactly once: in the pass's chain, a task signed off when the pass reaches it stands, after the whole pass, no
longer at the acceptance whose sign-off moved it (at another place, or not running), or waits there for its
attestation; either way a later pass reads that sign-off no more. -/
theorem signed_place_left {st out : Stepping} (h : SignOffsSettled st out) (hl : st.s.lingers = false)
    (hh : ¬ AcceptanceHeld st.s) :
    ∃ X : Nat → Stepping, X 0 = st ∧
      ∀ k < st.s.tasks.length, SignedOff (X k).s ((X k).s.tasks.getD k default) →
        ((X st.s.tasks.length).s.tasks.getD k default).«at» ≠ ((X k).s.tasks.getD k default).«at» ∨
          ((X st.s.tasks.length).s.tasks.getD k default).state ≠ TaskRunning ∨
          ((X st.s.tasks.length).s.tasks.getD k default).wait = WaitAttestation := by
  obtain ⟨X, h0, hX, -, -⟩ := h.2 hl hh
  have hlen : ∀ m, m ≤ st.s.tasks.length → (X m).s.tasks.length = st.s.tasks.length := by
    intro m
    induction m with
    | zero => intro _; rw [h0]
    | succ m ih =>
      intro hm
      exact (signOffOne_frame (hX m (by omega))).2.trans (ih (by omega))
  refine ⟨X, h0, fun k hk hs => ?_⟩
  have hkeep : ∀ m, k + 1 ≤ m → m ≤ st.s.tasks.length →
      DoneOrSame ((X (k + 1)).s.tasks.getD k default) ((X m).s.tasks.getD k default) := by
    intro m
    induction m with
    | zero => intro h1; omega
    | succ m ih =>
      intro h1 h2
      by_cases hm : m + 1 = k + 1
      · rw [hm]; exact DoneOrSame.refl _
      · exact (ih (by omega) (by omega)).trans ((signOffOne_frame (hX m (by omega))).1 k (by omega))
  have hY := signOffOne_leaves (by rw [hlen k (by omega)]; exact hk) (hX k hk) hs
  rcases hkeep _ (by omega) (Nat.le_refl _) with he | ⟨-, he⟩
  · rw [he]; exact hY
  · rw [he]
    right; left
    show TaskDone ≠ TaskRunning
    decide

/-- Where no task stands signed off, the rule leaves the stepping. -/
theorem signOffs_none {st out : Stepping} (h : SignOffsSettled st out)
    (hn : ∀ k < st.s.tasks.length, ¬ SignedOff st.s (st.s.tasks.getD k default)) : out = st := by
  have hmoved : signOffMoved st = [] :=
    SignOffResettle.signOffMoved_none st fun k hk => by
      cases hs : signedOff st.s (st.s.tasks.getD k default)
      · rfl
      · exact absurd ((signedOff_iff _ _).mp hs) (hn k hk)
  by_cases hg : st.s.lingers = true ∨ AcceptanceHeld st.s
  · exact h.1 hg
  · simp only [not_or, Bool.not_eq_true] at hg
    obtain ⟨X, h0, hR, hX, -⟩ := h.2 hg.1 hg.2
    rw [hX (Or.inr hmoved)]
    have key : ∀ k, k ≤ st.s.tasks.length → X k = st := by
      intro k
      induction k with
      | zero => intro _; exact h0
      | succ k ih =>
        intro hk
        have hXk := ih (by omega)
        have hs : ¬ SignedOff (X k).s ((X k).s.tasks.getD k default) := by rw [hXk]; exact hn k (by omega)
        rw [(hR k (by omega)).2 hs, hXk]
    exact key _ (Nat.le_refl _)

/-! ## Fixtures -/

def ownerClaim : String := "L-1/architect"

/-- A step of a line, with its claim, whether it implements, and whether it is the owner's. -/
def fixStep (phase role claim : String) (impl : Bool := false) (own : Bool := false) : LineStep :=
  { (default : LineStep) with phase, role, claim, implements := impl, owner := own }

/-- The default steps' line: the implementer, the reviewer, the owner's acceptance, the retro and the merge. -/
def defaultLine : List LineStep :=
  [fixStep Implementing Implementer "i" true, fixStep Reviewing Reviewer "r",
   fixStep Accepting Architect ownerClaim false true, fixStep Retro Implementer "i", fixStep Merging Merger "m"]

/-- The reviewer's completed row of task `a`'s review, place 2: the report the acceptance accepts. -/
def reviewRow : Row := { (default : Row) with
  task := "a", place := 2, role := Reviewer, claim := "r", commit := "h1", summary := "approved", record := "rec-r",
  version := 1, report := "{\"head\":\"h1\"}", session := "s-r", completed := 150 }

/-- The owner's sign-off of task `a`'s acceptance, place 3, as the loader presents it: the acceptance's row completed at
the moment of the sign-off, holding nothing else. -/
def signOffRow : Row := { (default : Row) with task := "a", place := 3, role := Architect, completed := 200 }

/-- Task `a` of `L-7`, a plan that does not attest, stands at its owner's acceptance (place 3) on the default steps'
line, signed off; the reviewer's run of entry 1 and the acceptance's run are kept. -/
def signedState : State := { (default : State) with
  issue := "L-7", tree := "L-1", generation := 1, owner := ownerClaim, lastEffect := 4,
  tasks := [{ (default : Task) with id := "a", «at» := 3, state := TaskRunning, line := defaultLine }],
  runs := [{ (default : Run) with task := "a", place := 2, role := Reviewer, claim := "r", entry := 1, given := true },
           { (default : Run) with task := "a", place := 3, role := Architect, claim := ownerClaim }],
  rows := [reviewRow, signOffRow] }

/-- `signedState` as the sign-off pass reaches it in a `Settle` at 300. -/
def signedAt : Stepping := { s := signedState, effects := [], «at» := 300 }

/-- `signedState` with an issue beneath `L-7` still in the workflow. -/
def beneathState : State := { signedState with beneath := ["L-9"] }

/-- `signedState` with a root resting on `L-7`'s approval still in the workflow. -/
def restingState : State := { signedState with resting := [{ key := "L-20", steps := ["spec"], phase := Implementing }] }

/-- `signedState` with an open Dispatch child. -/
def openChildState : State := { signedState with openChildren := [{ key := "L-8", status := "todo", cycle := "" }] }

/-- `signedState` on a plan that attests: task `a`'s line merges and its acceptance is its last step, so its sign-off's
move reads the merge's gate, which no merge or attestation of `a` opens. -/
def attestingState : State := { signedState with attests := true }

/-- `attestingState` as the sign-off pass reaches it in a `Settle` at 300. -/
def attestingAt : Stepping := { s := attestingState, effects := [], «at» := 300 }

/-! ## The axioms check -/

/-- info: 'Workflow.SignOffRules.signOffs_settled' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOffs_settled
/-- info: 'Workflow.SignOffRules.signOffsFor_copy' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOffsFor_copy
/-- info: 'Workflow.SignOffRules.signOffs_unique' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOffs_unique
/-- info: 'Workflow.SignOffRules.signOffs_is_the_copy' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOffs_is_the_copy
/-- info: 'Workflow.SignOffRules.refutes_of_differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_of_differs
/-- info: 'Workflow.SignOffRules.signOffs_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOffs_frame
/-- info: 'Workflow.SignOffRules.signOffs_none' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOffs_none
/-- info: 'Workflow.SignOffRules.signed_place_left' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signed_place_left
/-- info: 'Workflow.SignOffRules.signOffOne_held' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms signOffOne_held

end SignOffRules

end Workflow
