import Cores.ProgressLine.Workflow.SettleStill
import Cores.ProgressLine.Workflow.SettleWaits
import Cores.ProgressLine.Workflow.SettleKeeps
import Cores.ProgressLine.Workflow.RerunDone

namespace ProgressLine
open _root_.Workflow

/-!
# The settle is a fixpoint of its pass (INFRA-6532, #10082)

LEGION decided at 2026-12-18 01:41Z that `settleAttestations` repeats its whole pass (`settlePass`: the finish, then
the rejoins, the gate reads and the moves) until a pass changes nothing, bounded by the task count, so that no fact
ends where one more settle with nothing between would move anything. This module proves the decision's guarantee of
the copy:

- `settle_pass_quiet`: the loop's stop test is sound. A pass that emits no effect and makes no task done changes
  nothing at all, so the loop stops only at a fixpoint.
- `settle_bound`: one pass more than the tasks reaches a fixpoint. A pass that moves no task on and enters no review
  again leaves a state the next pass keeps (`SettleStill.pass_after_still`): its finishes and rejoins enable nothing in
  the next pass, and its tells and ancestry reads are all already emitted. A pass that moves a task on, or enters a
  review again (R13's stale-pass rerun, LEGION 2026-12-18 08:34Z), lowers the count of tasks that run and wait for their
  attestation (`moves_lower_waits`, `reenters_lower_waits`), which no pass raises (`SettleWaits.waits_pass`). So at
  most as many passes as there are tasks move a task on or enter a review again, and the pass after the last of them is
  the last that changes anything.
- `settle_fixpoint`, `settle_again`: one more pass, or one more whole settle, with nothing between, changes nothing.
- `settle_repeats`: the settle is the pass repeated to its first fixpoint, at most one pass more than the tasks.
-/

namespace Workflow

namespace SettleFixpoint

open SettleFrame SettleAttest SettleRepeat SettleWaits SettleStill

set_option linter.unusedSimpArgs false

/-! ## Effects only grow; a step that emits nothing changes nothing -/

/-- `b` is `a`, or holds more effects than `a`. -/
def Quiet (a b : Stepping) : Prop := Ext a b ∧ (b = a ∨ a.effects.length < b.effects.length)

theorem Quiet.refl (a : Stepping) : Quiet a a := ⟨Ext.refl a, Or.inl rfl⟩

theorem Quiet.trans {a b c : Stepping} (h1 : Quiet a b) (h2 : Quiet b c) : Quiet a c := by
  refine ⟨h1.1.trans h2.1, ?_⟩
  rcases h2.2 with h | h
  · rw [h]; exact h1.2
  · right
    have := h1.1.le
    omega

theorem Quiet.eq {a b : Stepping} (h : Quiet a b) (hl : b.effects.length ≤ a.effects.length) : b = a := by
  rcases h.2 with h | h
  · exact h
  · omega

theorem quiet_emit (a : Stepping) (b : Stepping) (e : Effect) (hb : b.effects = a.effects) :
    Quiet a (emit b e).2 := by
  refine ⟨⟨[{ e with id := b.s.lastEffect + 1 }], by simp [emit, hb]⟩, Or.inr ?_⟩
  simp [emit, hb]

/-- `tellInputHead` changes nothing or emits a tell. -/
theorem quiet_tellInputHead (st : Stepping) (input source verdict head : String) :
    Quiet st (tellInputHead st input source verdict head) := by
  unfold tellInputHead
  simp only [Id.run_pure, Id.run_bind]
  refine forIn_invariant _ st _ (Quiet st) (Quiet.refl _) ?_
  rintro id p h
  repeat' split
  all_goals first
    | exact h
    | exact h.trans (quiet_emit _ _ _ rfl)

/-- `queueAttestationRead` changes nothing or emits a read. -/
theorem quiet_queue (st : Stepping) (s : State) (T : Task) : Quiet st (queueAttestationRead st s T) := by
  unfold queueAttestationRead
  dsimp only
  repeat' split
  all_goals first
    | exact Quiet.refl _
    | exact quiet_emit _ _ _ rfl

theorem foldl_quiet {α : Type} (f : Stepping → α → Stepping) (hf : ∀ x a, Quiet x (f x a)) :
    ∀ (l : List α) (x : Stepping), Quiet x (l.foldl f x)
  | [], x => Quiet.refl x
  | a :: l, x => (hf x a).trans (foldl_quiet f hf l (f x a))

theorem quiet_roundTells (X : Stepping) : Quiet X (roundTells X) := by
  unfold roundTells
  refine foldl_quiet _ (fun x t => ?_) _ _
  split
  · exact Quiet.refl _
  · refine foldl_quiet _ (fun y a => ?_) _ _
    split
    · exact quiet_tellInputHead _ _ _ _ _
    · exact Quiet.refl _

theorem quiet_roundReads (s : State) (X : Stepping) : Quiet X (roundReads s X) := by
  unfold roundReads
  refine foldl_quiet _ (fun x t => ?_) _ _
  split
  · exact Quiet.refl _
  · exact quiet_queue _ _ _

/-! ## The rounds' count of done tasks -/

theorem ext_roundWritten (X : Stepping) : Ext X (roundWritten X) := by
  have h := (quiet_roundTells X).trans (quiet_roundReads X.s (roundTells X))
  obtain ⟨l, hl⟩ := h.1
  exact ⟨l, by unfold roundWritten; exact hl⟩

theorem roundWritten_frozen (X : Stepping) (he : (roundWritten X).effects.length ≤ X.effects.length)
    (ht : SettleAttest.roundOf X.s X.s.tasks = X.s.tasks) : roundWritten X = X := by
  have h := (quiet_roundTells X).trans (quiet_roundReads X.s (roundTells X))
  have hq : roundReads X.s (roundTells X) = X := h.eq (by unfold roundWritten at he; exact he)
  unfold roundWritten
  rw [hq, ht]

theorem roundsWritten_mono : ∀ (n : Nat) (X : Stepping),
    Ext X (roundsWritten n X) ∧ doneCount X.s.tasks ≤ doneCount (roundsWritten n X).s.tasks
  | 0, X => ⟨Ext.refl X, Nat.le_refl _⟩
  | n + 1, X => by
    unfold roundsWritten
    have hc := (roundOf_count X.s X.s.tasks).1
    split
    · exact ⟨ext_roundWritten X, by rw [roundWritten_tasks]; exact hc⟩
    · obtain ⟨h1, h2⟩ := roundsWritten_mono n (roundWritten X)
      refine ⟨(ext_roundWritten X).trans h1, ?_⟩
      rw [roundWritten_tasks] at h2
      omega

/-- The rounds that emit nothing and make no task done change nothing. -/
theorem roundsWritten_frozen : ∀ (n : Nat) (X : Stepping),
    (roundsWritten n X).effects.length ≤ X.effects.length →
    doneCount (roundsWritten n X).s.tasks ≤ doneCount X.s.tasks → roundsWritten n X = X
  | 0, _, _, _ => rfl
  | n + 1, X, he, hd => by
    unfold roundsWritten at he hd ⊢
    by_cases hc : doneCount (SettleAttest.roundOf X.s X.s.tasks) = doneCount X.s.tasks
    · rw [if_pos hc] at he hd ⊢
      exact roundWritten_frozen X he ((roundOf_count X.s X.s.tasks).2 hc)
    · rw [if_neg hc] at he hd ⊢
      have hm := (roundsWritten_mono n (roundWritten X)).2
      rw [roundWritten_tasks] at hm
      have hlt := (roundOf_count X.s X.s.tasks).1
      exact absurd (by omega : doneCount (SettleAttest.roundOf X.s X.s.tasks) = doneCount X.s.tasks) hc

/-! ## The loop's stop test is sound: a pass that emits nothing and makes no task done changes nothing -/

theorem ext_of_grows {a b : Stepping} (h : Grows a b) : Ext a b := h

theorem ext_finish (st : Stepping) : Ext st (finishAttested st) := by
  rw [finishAttested_eq]
  exact (roundsWritten_mono _ st).1

theorem count_finish (st : Stepping) : doneCount st.s.tasks ≤ doneCount (finishAttested st).s.tasks := by
  rw [finishAttested_eq]
  exact (roundsWritten_mono _ st).2

/-- A write of one task's wait keeps the count of done tasks. -/
theorem doneCount_set_wait : ∀ (l : List Task) (k : Nat) (w : String),
    doneCount (l.set k { l.getD k default with wait := w }) = doneCount l
  | [], _, _ => rfl
  | t :: l, 0, w => by
    simp only [List.set_cons_zero, List.getD_cons_zero, doneCount_cons]
  | t :: l, k + 1, w => by
    simp only [List.set_cons_succ, List.getD_cons_succ, doneCount_cons]
    rw [doneCount_set_wait l k w]

theorem count_queue (st : Stepping) (s : State) (T : Task) :
    (queueAttestationRead st s T).s.tasks = st.s.tasks := by
  unfold queueAttestationRead
  dsimp only
  repeat' split
  all_goals rfl

/-- A move held at the merge's gate makes no task not done, and emits at least what the gate read does. -/
theorem held_mono (X : Stepping) (k : Nat) :
    Ext X (waitAttestation (gateRead X k) k) ∧
      doneCount X.s.tasks ≤ doneCount (waitAttestation (gateRead X k) k).s.tasks ∧
      Ext (roundsWritten (X.s.tasks.length + 1) X) (waitAttestation (gateRead X k) k) ∧
      doneCount (roundsWritten (X.s.tasks.length + 1) X).s.tasks ≤
        doneCount (waitAttestation (gateRead X k) k).s.tasks := by
  have hR := roundsWritten_mono (X.s.tasks.length + 1) X
  unfold gateRead
  dsimp only
  generalize roundsWritten (X.s.tasks.length + 1) X = R at hR ⊢
  have hQ := quiet_queue R R.s (R.s.tasks.getD k default)
  have hQt := count_queue R R.s (R.s.tasks.getD k default)
  generalize queueAttestationRead R R.s (R.s.tasks.getD k default) = Q at hQ hQt ⊢
  split
  · have hW : Ext R (waitAttestation R k) := (frame_waitAttestation R k).1.2.2.2
    have hWc : doneCount (waitAttestation R k).s.tasks = doneCount R.s.tasks := by
      rw [waitAttestation_setTasks, doneCount_set_wait]
    refine ⟨hR.1.trans hW, ?_, hW, ?_⟩
    · rw [hWc]; exact hR.2
    · rw [hWc]; exact Nat.le_refl _
  · have hW : Ext Q (waitAttestation Q k) := (frame_waitAttestation Q k).1.2.2.2
    have hWc : doneCount (waitAttestation Q k).s.tasks = doneCount Q.s.tasks := by
      rw [waitAttestation_setTasks, doneCount_set_wait]
    have hRQ : Ext R (waitAttestation Q k) := hQ.1.trans hW
    refine ⟨hR.1.trans hRQ, ?_, hRQ, ?_⟩
    · rw [hWc, hQt]; exact hR.2
    · rw [hWc, hQt]; exact Nat.le_refl _

/-- `settlePass`'s stop test is sound: a `settlePass` that emits no effect and makes no task done changes nothing. -/
theorem pass_quiet (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hq : (settlePass x).effects.length = x.effects.length ∧ doneTasks (settlePass x).s.tasks = doneTasks x.s.tasks) :
    settlePass x = x := by
  by_cases hg : x.s.attests = false ∨ x.s.lingers = true
  · exact pass_idle x hg
  have ha : x.s.attests = true := by
    cases h : x.s.attests
    · exact absurd (Or.inl h) hg
    · rfl
  have hl : x.s.lingers = false := by
    cases h : x.s.lingers
    · rfl
    · exact absurd (Or.inr h) hg
  have hL := settle_loop x hN ha hl
  generalize hn : (finishAttested x).s.tasks.length = n at hL
  have hX : settlePass x = settleAt x n := hL.2.2.2.2.1
  have hsteps : ∀ k, k < n → SettleStep x k (settleAt x k) (settleAt x (k + 1)) := hL.2.2.2.2.2.1
  have hgood : ∀ k, k < n → SettleAttest.Good x k (settlePass x) := fun k hk => hL.2.2.2.1 k hk
  obtain ⟨hqe, hqd⟩ := hq
  obtain ⟨m, hm, -⟩ := (settled_pass x hN).2.2.2
  have hm0 : m = [] := by
    rw [hm, List.length_append] at hqe
    exact List.eq_nil_of_length_eq_zero (by omega)
  have hxe : (settlePass x).effects = x.effects := by rw [hm, hm0, List.append_nil]
  have hlen' : ∀ k, k ≤ n → Ext (settleAt x k) (settlePass x) := fun k hk => by
    rw [hX]; exact ext_settleAt x hk (by rw [hn]; exact Nat.le_refl _)
  have hlen : ∀ k, k ≤ n → (settleAt x k).effects.length ≤ x.effects.length := fun k hk => by
    rw [← hxe]; exact (hlen' k hk).le
  have hnorej : ∀ k, k < n → (RejoinsIdle x.s (x.s.tasks.getD k default) ∨
      RejoinsWaiting x.s (x.s.tasks.getD k default)) →
      (stepAt (x.s.tasks.getD k default) (firstAttesting (x.s.tasks.getD k default))).2 = false := by
    intro k hk hr
    cases hok : (stepAt (x.s.tasks.getD k default) (firstAttesting (x.s.tasks.getD k default))).2
    · rfl
    · obtain ⟨-, l, hl', f, hf, -⟩ := (hgood k hk).1 hr hok
      rw [hxe] at hl'
      have : l = [] := by
        have := congrArg List.length hl'
        rw [List.length_append] at this
        exact List.eq_nil_of_length_eq_zero (by omega)
      subst this
      exact absurd hf (List.not_mem_nil)
  have hnomove : ∀ k, k < n → SettleAttest.MovesOn x.s (x.s.tasks.getD k default) →
      GateRead (x.s.tasks.getD k default) ∧ ¬ GateOpensAt (settleAt x k) k := by
    intro k hk hmv
    by_cases hc : ¬ GateRead (x.s.tasks.getD k default) ∨ GateOpensAt (settleAt x k) k
    · obtain ⟨⟨l, hl', f, hf, -⟩, -⟩ := ((hgood k hk).2.1 hmv).1 hc
      rw [hxe] at hl'
      have : l = [] := by
        have := congrArg List.length hl'
        rw [List.length_append] at this
        exact List.eq_nil_of_length_eq_zero (by omega)
      subst this
      exact absurd hf (List.not_mem_nil)
    · simp only [not_or, Decidable.not_not] at hc
      exact ⟨hc.1, hc.2⟩
  have hlenF : (finishAttested x).s.tasks.length = x.s.tasks.length :=
    length_of_ids (whole_finishAttested x).1.2.2.1
  -- A review entered again emits its start, and the pass emitted nothing: no task re-enters its review.
  have hnoreenter : ∀ k, k < n → ¬ ReentersReview x.s (x.s.tasks.getD k default) := by
    intro k hk hR
    have hkx : k < x.s.tasks.length := by rw [← hlenF, hn]; exact hk
    have hne := (reenters_after_pass x hN ha hl k hkx hR).2.1
    obtain ⟨m', hm', hall⟩ := (settled_pass x hN).2.2.2
    have hm'0 : m' = [] := by
      rw [hxe] at hm'
      have := congrArg List.length hm'
      rw [List.length_append] at this
      exact List.eq_nil_of_length_eq_zero (by omega)
    rcases hall k with h | ⟨hp, -⟩ | ⟨-, ⟨h, -⟩ | ⟨f, hf, -⟩⟩
    · rw [h] at hne; exact hne hR.1.2.1
    · rw [hR.1.1] at hp; exact absurd hp (by decide)
    · exact hne h
    · rw [hm'0] at hf; exact absurd hf List.not_mem_nil
  have hstep : ∀ k, k < n → settleAt x (k + 1) = settleAt x k ∨
      (SettleAttest.MovesOn x.s (x.s.tasks.getD k default) ∧
        settleAt x (k + 1) = waitAttestation (gateRead (settleAt x k) k) k) := by
    intro k hk
    have hs := hsteps k hk
    unfold SettleStep at hs
    dsimp only at hs
    by_cases hr : RejoinsIdle x.s (x.s.tasks.getD k default) ∨ RejoinsWaiting x.s (x.s.tasks.getD k default)
    · exact Or.inl ((hs.1 hr).2 (hnorej k hk hr))
    · by_cases hmv : SettleAttest.MovesOn x.s (x.s.tasks.getD k default)
      · have hms := hs.2.1 hmv
        unfold MovedStep at hms
        dsimp only at hms
        obtain ⟨hgr, hgo⟩ := hnomove k hk hmv
        exact Or.inr ⟨hmv, (hms.2 hgr hgo).2.2.2⟩
      · exact Or.inl (hs.2.2.2 hr hmv (hnoreenter k hk))
  have hcount_step : ∀ k, k < n → doneCount (settleAt x k).s.tasks ≤ doneCount (settleAt x (k + 1)).s.tasks := by
    intro k hk
    rcases hstep k hk with h | ⟨-, h⟩
    · rw [h]; exact Nat.le_refl _
    · rw [h]; exact (held_mono _ k).2.1
  have hcount : ∀ i j, i ≤ j → j ≤ n → doneCount (settleAt x i).s.tasks ≤ doneCount (settleAt x j).s.tasks := by
    intro i j hij hj
    induction j with
    | zero => rw [Nat.le_zero.mp hij]; exact Nat.le_refl _
    | succ j ih =>
      rcases Nat.lt_or_eq_of_le hij with h | h
      · exact Nat.le_trans (ih (by omega) (by omega)) (hcount_step j (by omega))
      · rw [h]; exact Nat.le_refl _
  have hpc : doneCount (settlePass x).s.tasks = doneCount x.s.tasks := by
    rw [← doneTasks_eq, ← doneTasks_eq]; exact hqd
  have hall : ∀ k, k ≤ n → settleAt x k = x := by
    intro k hk
    induction k with
    | zero =>
      rw [settleAt_zero, finishAttested_eq]
      refine roundsWritten_frozen _ x ?_ ?_
      · rw [← finishAttested_eq, ← settleAt_zero]; exact hlen 0 (Nat.zero_le _)
      · rw [← finishAttested_eq, ← settleAt_zero, ← hpc, hX]
        exact hcount 0 n (Nat.zero_le _) (Nat.le_refl n)
    | succ k ih =>
      have hx := ih (by omega)
      rcases hstep k (by omega) with h | ⟨hmv, h⟩
      · rw [h, hx]
      · rw [hx] at h
        have hY := held_mono x k
        rw [← h] at hY
        obtain ⟨-, -, hRY, hRc⟩ := hY
        have hYe : (settleAt x (k + 1)).effects.length ≤ x.effects.length := hlen (k + 1) hk
        have hYc : doneCount (settleAt x (k + 1)).s.tasks ≤ doneCount x.s.tasks := by
          rw [← hpc, hX]; exact hcount (k + 1) n hk (Nat.le_refl n)
        have hR : roundsWritten (x.s.tasks.length + 1) x = x :=
          roundsWritten_frozen _ x (Nat.le_trans hRY.le hYe) (Nat.le_trans hRc hYc)
        have hG : gateRead x k = if onMain (x.s.tasks.getD k default) then x
            else queueAttestationRead x x.s (x.s.tasks.getD k default) := by
          unfold gateRead
          dsimp only
          rw [hR]
        by_cases hon : onMain (x.s.tasks.getD k default) = true
        · rw [h, hG, if_pos hon]
          exact waitAttestation_waiting x k hmv.1.2.1
        rw [if_neg hon] at hG
        have hQ := quiet_queue x x.s (x.s.tasks.getD k default)
        have hQY : Ext (queueAttestationRead x x.s (x.s.tasks.getD k default)) (settleAt x (k + 1)) := by
          rw [h, hG]; exact (frame_waitAttestation _ k).1.2.2.2
        have hQx : queueAttestationRead x x.s (x.s.tasks.getD k default) = x := hQ.eq (Nat.le_trans hQY.le hYe)
        rw [h, hG, hQx]
        exact waitAttestation_waiting x k hmv.1.2.1
  rw [hX]
  exact hall n (Nat.le_refl n)

/-- A rejoin changes nothing or emits. -/
theorem quiet_rejoin (x : Stepping) (n : Nat) : Quiet x (rejoinAttester x n) := by
  obtain ⟨hF, hr⟩ := rejoin_frame x n
  refine ⟨hF.1.2.2.2, ?_⟩
  rcases hr with hr | ⟨-, l, hl, f, hf, -⟩
  · exact Or.inl hr
  · right
    rw [hl, List.length_append]
    have : 0 < l.length := List.length_pos_of_mem hf
    omega

/-- The rerun of the done attesters changes nothing or emits. -/
theorem quiet_rerun (st : Stepping) : Quiet st (rerunDone st) :=
  rerunDone_inv (Quiet st) (fun x n hx => hx.trans (quiet_rejoin x n)) st (Quiet.refl st)

theorem ext_pass (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) : Ext x (settlePass x) := by
  obtain ⟨-, -, -, m, hm, -⟩ := settled_pass x hN
  exact ⟨m, hm⟩

/-- **The loop's stop test is sound.** A pass of the settle (the rerun, then `settlePass`) that emits no effect and
makes no task done (`PassQuiet`, the test `settleRounds` stops on) changes nothing: its input is a fixpoint. The rerun
emits a `join` for each task it takes, so a quiet pass reran no task. -/
theorem settle_pass_quiet (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (hq : PassQuiet x) :
    settlePassDone x = x := by
  obtain ⟨hqe, hqd⟩ := hq
  change (settlePass (rerunDone x)).effects.length = x.effects.length at hqe
  change doneTasks (settlePass (rerunDone x)).s.tasks = doneTasks x.s.tasks at hqd
  have hR := quiet_rerun x
  have hN' : ((rerunDone x).s.tasks.map (·.id)).Nodup := by rw [RerunDone.rerunDone_ids]; exact hN
  have hP := ext_pass (rerunDone x) hN'
  have hrx : rerunDone x = x := hR.eq (by have := hP.le; omega)
  change settlePass (rerunDone x) = x
  rw [hrx] at hqe hqd ⊢
  exact pass_quiet x hN ⟨hqe, hqd⟩

/-! ## A pass that moves a task on lowers the count of tasks waiting for their attestation -/

/-- The task runs and waits for its attestation: a pass can move it on. -/
def waiting (t : Task) : Bool := t.state == TaskRunning && t.wait == WaitAttestation

/-- The count of tasks of `ts` that run and wait for their attestation. -/
def waitCount (ts : List Task) : Nat := ts.countP waiting

theorem waitCount_le_length (ts : List Task) : waitCount ts ≤ ts.length := List.countP_le_length

/-- Where each task of `b` that waits is `a`'s at its index, `b` holds no more waiting tasks than `a`, and fewer where
some task of `a` that waits does not wait in `b`. -/
theorem waitCount_lt : ∀ (a b : List Task), a.length = b.length →
    (∀ j, waiting (b.getD j default) = true → b.getD j default = a.getD j default) →
    waitCount b ≤ waitCount a ∧
      ((∃ k, waiting (a.getD k default) = true ∧ waiting (b.getD k default) = false) → waitCount b < waitCount a)
  | [], [], _, _ => ⟨Nat.le_refl _, fun ⟨k, hk1, hk2⟩ => by
      simp only [List.getD_nil] at hk1 hk2
      rw [hk1] at hk2
      exact absurd hk2 (by decide)⟩
  | [], _ :: _, h, _ => absurd h (by simp)
  | _ :: _, [], h, _ => absurd h (by simp)
  | x :: a, y :: b, hl, hw => by
    have hl' : a.length = b.length := by simpa using hl
    have hw' : ∀ j, waiting (b.getD j default) = true → b.getD j default = a.getD j default := fun j h =>
      hw (j + 1) (by simpa using h)
    obtain ⟨ih1, ih2⟩ := waitCount_lt a b hl' hw'
    have hy : waiting y = true → y = x := fun h => hw 0 (by simpa using h)
    unfold waitCount at ih1 ih2 ⊢
    simp only [List.countP_cons]
    by_cases hyw : waiting y = true
    · have hyx := hy hyw
      have hxw : waiting x = true := by rw [← hyx]; exact hyw
      simp only [hyw, hxw, ↓reduceIte]
      refine ⟨by omega, fun ⟨k, hk1, hk2⟩ => ?_⟩
      cases k with
      | zero =>
        simp only [List.getD_cons_zero] at hk2
        rw [hyw] at hk2
        exact absurd hk2 (by decide)
      | succ k =>
        simp only [List.getD_cons_succ] at hk1 hk2
        have := ih2 ⟨k, hk1, hk2⟩
        omega
    · have hyf : waiting y = false := by simpa using hyw
      simp only [hyf, Bool.false_eq_true, ↓reduceIte]
      refine ⟨by split <;> omega, fun ⟨k, hk1, hk2⟩ => ?_⟩
      cases k with
      | zero =>
        simp only [List.getD_cons_zero] at hk1
        simp only [hk1, ↓reduceIte]
        omega
      | succ k =>
        simp only [List.getD_cons_succ] at hk1 hk2
        have := ih2 ⟨k, hk1, hk2⟩
        split <;> omega

theorem int64_succ_ne (a : Int64) : a + 1 ≠ a := by
  intro h
  have := congrArg Int64.toBitVec h
  simp at this

/-- **A pass that moves a task on lowers the count of tasks that run and wait for their attestation.** No pass raises
it (`SettleWaits.waits_pass`); the moved task stands past its place, or at the next one, waiting for nothing or for
its agent. -/
theorem moves_lower_waits (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hl : x.s.lingers = false) :
    waitCount (settlePass x).s.tasks ≤ waitCount x.s.tasks ∧
      ((∃ k, k < x.s.tasks.length ∧ SettleAttest.MovesOn x.s (x.s.tasks.getD k default) ∧
          (¬ GateRead (x.s.tasks.getD k default) ∨ GateOpensAt (settleAt x k) k)) →
        waitCount (settlePass x).s.tasks < waitCount x.s.tasks) := by
  have hW := waits_pass x hN
  have hids := (settled_pass x hN).2.2.1
  have hlen : x.s.tasks.length = (settlePass x).s.tasks.length := (length_of_ids hids).symm
  have hw : ∀ j, waiting ((settlePass x).s.tasks.getD j default) = true →
      (settlePass x).s.tasks.getD j default = x.s.tasks.getD j default := fun j h => by
    simp only [waiting, Bool.and_eq_true, beq_iff_eq] at h
    exact hW j h.1 h.2
  obtain ⟨h1, h2⟩ := waitCount_lt _ _ hlen hw
  refine ⟨h1, fun ⟨k, hk, hmv, hg⟩ => h2 ⟨k, ?_, ?_⟩⟩
  · simp only [waiting, Bool.and_eq_true, beq_iff_eq]
    exact ⟨hmv.1.1, hmv.1.2.1⟩
  · have hL := settle_loop x hN ha hl
    have hlf : k < (finishAttested x).s.tasks.length := by
      rw [length_of_ids (whole_finishAttested x).1.2.2.1]; exact hk
    have hgood := hL.2.2.2.1 k hlf
    obtain ⟨-, hmo⟩ := ((hgood.2.1 hmv).1 hg)
    obtain ⟨s', effs, -, -, hB, hMF, -, hd⟩ := hmo
    have hBl : k < (passedFrom (settleAt x k) k).s.tasks.length := by
      refine Decidable.byContradiction fun hc => ?_
      rw [List.getD_eq_getElem?_getD (l := (passedFrom (settleAt x k) k).s.tasks),
        List.getElem?_eq_none (Nat.le_of_not_lt hc), Option.getD_none] at hB
      have h1 := congrArg Task.state hB
      simp only at h1
      rw [hmv.1.1] at h1
      exact absurd h1 (by decide)
    obtain ⟨hpast, hnext⟩ := movesFrom_task hMF hB hBl
    simp only [waiting, Bool.and_eq_false_iff, bne_iff_ne]
    by_cases hp : (x.s.tasks.getD k default).«at» + 1 > Int64.ofNat (x.s.tasks.getD k default).line.length
    · right
      have hw0 := hpast hp
      rcases hd with hd | ⟨-, hd⟩
      · rw [hd, hw0]; decide
      · rw [hd]; simp only; decide
    · have hat : ((settlePass x).s.tasks.getD k default).«at» = (x.s.tasks.getD k default).«at» + 1 := by
        rcases hd with hd | ⟨-, hd⟩
        · rw [hd]; exact hnext hp
        · rw [hd]; exact hnext hp
      by_cases hwt : waiting ((settlePass x).s.tasks.getD k default) = true
      · have := congrArg Task.at (hw k hwt)
        rw [hat] at this
        exact absurd this (int64_succ_ne _)
      · simp only [waiting, Bool.and_eq_true, beq_iff_eq, not_and] at hwt
        by_cases hr : ((settlePass x).s.tasks.getD k default).state = TaskRunning
        · exact Or.inr (by simpa using hwt hr)
        · exact Or.inl (by simpa using hr)

/-- **A pass that enters a review again lowers the count of tasks that run and wait for their attestation** (R13's
stale-pass rerun, LEGION 2026-12-18 08:34Z): no pass raises it, and the task whose review the pass enters again no
longer waits for its attestation (`reenters_after_pass`). -/
theorem reenters_lower_waits (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (ha : x.s.attests = true)
    (hl : x.s.lingers = false) :
    (∃ k, k < x.s.tasks.length ∧ ReentersReview x.s (x.s.tasks.getD k default)) →
      waitCount (settlePass x).s.tasks < waitCount x.s.tasks := by
  rintro ⟨k, hk, hR⟩
  have hW := waits_pass x hN
  have hids := (settled_pass x hN).2.2.1
  have hlen : x.s.tasks.length = (settlePass x).s.tasks.length := (length_of_ids hids).symm
  have hw : ∀ j, waiting ((settlePass x).s.tasks.getD j default) = true →
      (settlePass x).s.tasks.getD j default = x.s.tasks.getD j default := fun j h => by
    simp only [waiting, Bool.and_eq_true, beq_iff_eq] at h
    exact hW j h.1 h.2
  obtain ⟨-, h2⟩ := waitCount_lt _ _ hlen hw
  refine h2 ⟨k, ?_, ?_⟩
  · simp only [waiting, Bool.and_eq_true, beq_iff_eq]
    exact ⟨hR.1.1, hR.1.2.1⟩
  · have hne := (reenters_after_pass x hN ha hl k hk hR).2.1
    have hb : (((settlePass x).s.tasks.getD k default).wait == WaitAttestation) = false := by simpa using hne
    simp only [waiting, hb, Bool.and_false]

/-! ## The bound and the guarantee -/

theorem passes_ids : ∀ (k : Nat) (st : Stepping), (st.s.tasks.map (·.id)).Nodup →
    ((passes k st).s.tasks.map (·.id)).Nodup ∧ (passes k st).s.tasks.length = st.s.tasks.length
  | 0, _, h => ⟨h, rfl⟩
  | k + 1, st, h => by
    have hids := (settled_passDone st h).2.2.1
    have h' : ((settlePassDone st).s.tasks.map (·.id)).Nodup := by rw [hids]; exact h
    obtain ⟨h1, h2⟩ := passes_ids k (settlePassDone st) h'
    exact ⟨h1, h2.trans (length_of_ids hids)⟩

/-- A pass keeps whether the plan attests and whether the tree lingers. -/
theorem pass_attests (x : Stepping) :
    (settlePass x).s.attests = x.s.attests ∧ (settlePass x).s.lingers = x.s.lingers := by
  refine ⟨?_, (SettleKeeps.Kept.settlePass (SettleKeeps.Kept.refl x)).2.2.2.1⟩
  rw [settlePass_eq]
  split
  · rfl
  · show (forIn (finishAttested x).s.tasks (finishAttested x) (settleBody (finishAttested x).s)).s.attests = _
    refine forIn_invariant _ _ _ (fun (y : Stepping) => y.s.attests = x.s.attests) (finishAttested_attests x) ?_
    intro t y hy
    rw [settleBody_yield]
    show (settleStep _ t y).s.attests = _
    rw [settleStep_attests]
    exact hy

/-- A pass of the settle, the rerun then `settlePass`, keeps them too. -/
theorem passDone_attests (x : Stepping) :
    (settlePassDone x).s.attests = x.s.attests ∧ (settlePassDone x).s.lingers = x.s.lingers := by
  obtain ⟨h1, h2⟩ := pass_attests (rerunDone x)
  exact ⟨h1.trans (RerunDone.rerunDone_attests x), h2.trans (RerunDone.rerunDone_lingers x)⟩

theorem passes_attests : ∀ (k : Nat) (st : Stepping),
    (passes k st).s.attests = st.s.attests ∧ (passes k st).s.lingers = st.s.lingers
  | 0, _ => ⟨rfl, rfl⟩
  | k + 1, st => by
    obtain ⟨h1, h2⟩ := passes_attests k (settlePassDone st)
    obtain ⟨h3, h4⟩ := passDone_attests st
    exact ⟨h1.trans h3, h2.trans h4⟩

/-- From a fixpoint, every later pass stays there. -/
theorem passes_fixed {st : Stepping} {k : Nat} (h : settlePassDone (passes k st) = passes k st) :
    ∀ j, k ≤ j → passes j st = passes k st := by
  intro j hj
  induction j with
  | zero => rw [Nat.le_zero.mp hj]
  | succ j ih =>
    rcases Nat.lt_or_eq_of_le hj with h' | h'
    · rw [passes_succ', ih (by omega), h]
    · rw [h']

/-- The rerun raises no count of tasks waiting for their attestation: it takes only done tasks. -/
theorem waits_rerun_le (y : Stepping) : waitCount (rerunDone y).s.tasks ≤ waitCount y.s.tasks := by
  have hW := waits_rerun y
  have hlen : y.s.tasks.length = (rerunDone y).s.tasks.length := (length_of_ids (RerunDone.rerunDone_ids y)).symm
  refine (waitCount_lt _ _ hlen fun j h => ?_).1
  simp only [waiting, Bool.and_eq_true, beq_iff_eq] at h
  exact hW j h.1 h.2

/-- The pass after a pass that moved no task: its rerun takes nothing (`RerunDone.still_clear`), and its `settlePass`
changes nothing (`SettleStill.pass_after_still`). -/
theorem passDone_after_still (y : Stepping) (hN : (y.s.tasks.map (·.id)).Nodup) (ha : y.s.attests = true)
    (hl : y.s.lingers = false) (hm : NoMove (rerunDone y)) :
    settlePassDone (settlePassDone y) = settlePassDone y := by
  have hg : ¬ (y.s.attests = false ∨ y.s.lingers = true) := by simp [ha, hl]
  have hN' : ((rerunDone y).s.tasks.map (·.id)).Nodup := by rw [RerunDone.rerunDone_ids]; exact hN
  have ha' : (rerunDone y).s.attests = true := (RerunDone.rerunDone_attests y).trans ha
  have hl' : (rerunDone y).s.lingers = false := (RerunDone.rerunDone_lingers y).trans hl
  have hc : ∀ u ∈ (rerunDone y).s.tasks, rerunsDone (rerunDone y).s u = false :=
    RerunDone.all_of_getD (P := fun u => rerunsDone (rerunDone y).s u = false) (RerunDone.rerunDone_clear y hN hg)
  have hfix : rerunDone (settlePass (rerunDone y)) = settlePass (rerunDone y) :=
    RerunDone.rerunDone_fixed _ (RerunDone.still_clear _ hN' ha' hl' hm hc)
  change settlePass (rerunDone (settlePass (rerunDone y))) = settlePass (rerunDone y)
  rw [hfix]
  exact pass_after_still _ hN' ha' hl' hm

/-- **The bound.** One pass more than the tasks reaches a fixpoint of the pass, the rerun included: at most as many
passes as there are tasks move a task on or enter a review again (each lowers the count of tasks waiting for their
attestation, `moves_lower_waits` and `reenters_lower_waits`, which neither the rerun, `waits_rerun_le`, nor a pass
raises), and the pass after the last of them takes no task to rerun (a pass that moves no task and enters no review
again makes none rerunnable, `RerunDone.still_clear`) and leaves a state the next pass keeps. A later pass's rerun may
take a task an earlier pass's move made rerunnable (`Faults/RerunLater.lean` shows one); that earlier pass moved a
task, so it counts against the bound. -/
theorem settle_bound (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    settlePassDone (passes (st.s.tasks.length + 1) st) = passes (st.s.tasks.length + 1) st := by
  by_cases hg : st.s.attests = false ∨ st.s.lingers = true
  · have h0 : settlePassDone (passes 0 st) = passes 0 st := passDone_idle st hg
    rw [passes_fixed h0 _ (Nat.zero_le _)]
    exact h0
  have ha : st.s.attests = true := by
    cases h : st.s.attests
    · exact absurd (Or.inl h) hg
    · rfl
  have hl : st.s.lingers = false := by
    cases h : st.s.lingers
    · rfl
    · exact absurd (Or.inr h) hg
  have hNi : ∀ i, ((passes i st).s.tasks.map (·.id)).Nodup := fun i => (passes_ids i st hN).1
  have hai : ∀ i, (passes i st).s.attests = true := fun i => (passes_attests i st).1.trans ha
  have hli : ∀ i, (passes i st).s.lingers = false := fun i => (passes_attests i st).2.trans hl
  have hNr : ∀ i, ((rerunDone (passes i st)).s.tasks.map (·.id)).Nodup := fun i => by
    rw [RerunDone.rerunDone_ids]; exact hNi i
  have har : ∀ i, (rerunDone (passes i st)).s.attests = true := fun i =>
    (RerunDone.rerunDone_attests _).trans (hai i)
  have hlr : ∀ i, (rerunDone (passes i st)).s.lingers = false := fun i =>
    (RerunDone.rerunDone_lingers _).trans (hli i)
  by_cases hex : ∃ i, i ≤ st.s.tasks.length ∧ NoMove (rerunDone (passes i st))
  · obtain ⟨i, hi, hnm⟩ := hex
    have hfix : settlePassDone (passes (i + 1) st) = passes (i + 1) st := by
      rw [passes_succ']
      exact passDone_after_still _ (hNi i) (hai i) (hli i) hnm
    rw [passes_fixed hfix _ (by omega)]
    exact hfix
  · have hdec : ∀ i, i ≤ st.s.tasks.length →
        waitCount (passes (i + 1) st).s.tasks < waitCount (passes i st).s.tasks := by
      intro i hi
      have hnm : ¬ NoMove (rerunDone (passes i st)) := fun h => hex ⟨i, hi, h⟩
      unfold NoMove at hnm
      rw [passes_succ']
      refine Nat.lt_of_lt_of_le ?_ (waits_rerun_le _)
      by_cases hA : ∀ k, k < (rerunDone (passes i st)).s.tasks.length →
          SettleAttest.MovesOn (rerunDone (passes i st)).s ((rerunDone (passes i st)).s.tasks.getD k default) →
          GateRead ((rerunDone (passes i st)).s.tasks.getD k default) ∧
            ¬ GateOpensAt (settleAt (rerunDone (passes i st)) k) k
      · refine reenters_lower_waits _ (hNr i) (har i) (hlr i) ?_
        exact Classical.byContradiction fun hno => hnm ⟨hA, fun k hk hr => hno ⟨k, hk, hr⟩⟩
      · have hmv : ∃ k, k < (rerunDone (passes i st)).s.tasks.length ∧
            SettleAttest.MovesOn (rerunDone (passes i st)).s ((rerunDone (passes i st)).s.tasks.getD k default) ∧
            (¬ GateRead ((rerunDone (passes i st)).s.tasks.getD k default) ∨
              GateOpensAt (settleAt (rerunDone (passes i st)) k) k) := by
          refine Classical.byContradiction fun hno => hA fun k hk hm => ?_
          refine ⟨Classical.byContradiction fun hr => hno ⟨k, hk, hm, Or.inl hr⟩,
            fun ho => hno ⟨k, hk, hm, Or.inr ho⟩⟩
        exact (moves_lower_waits _ (hNr i) (har i) (hlr i)).2 hmv
    have hsum : ∀ i, i ≤ st.s.tasks.length + 1 → waitCount (passes i st).s.tasks + i ≤ waitCount st.s.tasks := by
      intro i hi
      induction i with
      | zero => exact Nat.le_refl _
      | succ i ih =>
        have h1 := ih (by omega)
        have h2 := hdec i (by omega)
        omega
    have := hsum (st.s.tasks.length + 1) (Nat.le_refl _)
    have := waitCount_le_length st.s.tasks
    omega

/-- **The settle is a fixpoint of its pass**: one more pass of the settle of the attestations, the rerun of the done
attesters included, with nothing between, changes nothing (LEGION, 2026-12-18 01:41Z, on #10082, and 15:08Z, (b)). -/
theorem settle_fixpoint (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    settlePassDone (settleAttestations st) = settleAttestations st := by
  unfold settleAttestations
  rcases settleRounds_stop (st.s.tasks.length + 1) st with ⟨-, h⟩ | ⟨k, hk, hq, -, h⟩
  · rw [h]; exact settle_bound st hN
  · have hNk := (passes_ids k st hN).1
    have hfix := settle_pass_quiet _ hNk hq
    rw [h, hfix, hfix]

/-- The settle's result is a fixpoint of each part of its pass: the rerun takes no task, and `settlePass` changes
nothing. -/
theorem settle_fixpoint_parts (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    rerunDone (settleAttestations st) = settleAttestations st ∧
      settlePass (settleAttestations st) = settleAttestations st := by
  have hf := settle_fixpoint st hN
  have hNs : ((settleAttestations st).s.tasks.map (·.id)).Nodup := by rw [(settled_settle st hN).2.2.1]; exact hN
  have hN' : ((rerunDone (settleAttestations st)).s.tasks.map (·.id)).Nodup := by
    rw [RerunDone.rerunDone_ids]; exact hNs
  have hP := ext_pass (rerunDone (settleAttestations st)) hN'
  have hr : rerunDone (settleAttestations st) = settleAttestations st :=
    (quiet_rerun _).eq (by
      have := hP.le
      have he : (settlePass (rerunDone (settleAttestations st))).effects.length =
          (settleAttestations st).effects.length := by
        have := congrArg (fun x => x.effects.length) hf
        exact this
      omega)
  refine ⟨hr, ?_⟩
  have := hf
  change settlePass (rerunDone (settleAttestations st)) = settleAttestations st at this
  rw [hr] at this
  exact this

/-- One more whole settle of the attestations, with nothing between, changes nothing. -/
theorem settle_again (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    settleAttestations (settleAttestations st) = settleAttestations st :=
  settle_of_pass_eq (settle_fixpoint st hN)

/-- A pass that changes nothing is quiet. -/
theorem quiet_of_eq {x : Stepping} (h : settlePassDone x = x) : PassQuiet x := by
  unfold PassQuiet
  rw [h]
  exact ⟨rfl, rfl⟩

/-- **The settle, whole**: the pass repeated from `st` to its first fixpoint, which at most one pass more than the
tasks reaches. With `settle_moves`, which states each pass, this states what the settle does. -/
theorem settle_repeats (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    ∃ k, k ≤ st.s.tasks.length + 1 ∧ settleAttestations st = passes k st ∧
      (∀ i, i < k → passes (i + 1) st ≠ passes i st) ∧ settlePassDone (passes k st) = passes k st := by
  unfold settleAttestations
  rcases settleRounds_stop (st.s.tasks.length + 1) st with ⟨hnq, h⟩ | ⟨k, hk, hq, hfirst, h⟩
  · refine ⟨st.s.tasks.length + 1, Nat.le_refl _, h, fun i hi he => hnq i hi ?_, settle_bound st hN⟩
    rw [passes_succ'] at he
    exact quiet_of_eq he
  · have hfix := settle_pass_quiet _ (passes_ids k st hN).1 hq
    refine ⟨k, by omega, by rw [h, hfix], fun i hi he => hfirst i hi ?_, hfix⟩
    rw [passes_succ'] at he
    exact quiet_of_eq he

/-! ## The guarantee, over a settle -/

/-- One more settle of the attestations with nothing between changes nothing: the guarantee LEGION decided at
2026-12-18 01:41Z, over a settle `settle`, so a plant of the old single pass is refuted by it. -/
def SettleAgainStill (settle : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → settle (settle st) = settle st

/-- **The copy's settle meets the guarantee.** -/
theorem settle_again_still : SettleAgainStill settleAttestations := fun st hN => settle_again st hN

end SettleFixpoint

/-- info: 'ProgressLine.Workflow.SettleFixpoint.settle_pass_quiet' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.settle_pass_quiet
/-- info: 'ProgressLine.Workflow.SettleFixpoint.moves_lower_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.moves_lower_waits
/-- info: 'ProgressLine.Workflow.SettleFixpoint.reenters_lower_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.reenters_lower_waits
/-- info: 'ProgressLine.Workflow.SettleFixpoint.settle_bound' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.settle_bound
/-- info: 'ProgressLine.Workflow.SettleFixpoint.settle_fixpoint' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.settle_fixpoint
/-- info: 'ProgressLine.Workflow.SettleFixpoint.settle_again' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.settle_again
/-- info: 'ProgressLine.Workflow.SettleFixpoint.settle_repeats' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.settle_repeats
/-- info: 'ProgressLine.Workflow.SettleFixpoint.settle_again_still' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.settle_again_still
/-- info: 'ProgressLine.Workflow.SettleFixpoint.settle_fixpoint_parts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.settle_fixpoint_parts

end Workflow

end ProgressLine
