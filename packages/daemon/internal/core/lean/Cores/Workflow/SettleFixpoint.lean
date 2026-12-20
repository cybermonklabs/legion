import Cores.Workflow.SettleStill
import Cores.Workflow.SettleWaits
import Cores.Workflow.SettleKeeps
import Cores.Workflow.RerunDone

/-!
# The settle is a fixpoint of its pass

`settleAttestations` repeats its whole pass until a pass changes nothing, bounded by the task count, so that no fact
ends where one more settle with nothing between would move anything. The pass is `settlePassDone`: the rerun of the
done attesters (`rerunDone`), then `settlePass` (the finish, then the rejoins, the gate reads and the moves). This
module proves that guarantee of the copy:

- `settle_pass_quiet`: the loop's stop test is sound. A pass that emits no effect, makes no task done and leaves the
  count of tasks waiting for a verifying changes nothing at all, so the loop stops only at a fixpoint: the rerun emits
  a join for each task it takes (`quiet_rerun`), and `settlePass`'s own stop test is sound (`pass_quiet`): a hold
  while a task verifies (`waitVerifying`), of a passed task or of one that runs and waits for its attestation, raises
  that count.
- `settle_bound`: one pass more than the tasks reaches a fixpoint. A pass whose `settlePass` moves no task on leaves a
  state the next pass keeps (`passDone_after_still`): the next rerun takes no task (`RerunDone.still_clear`), and the
  next `settlePass` changes nothing (`SettleStill.pass_after_still`). A pass whose `settlePass` moves a task on lowers
  the count of tasks that run and wait for their attestation (`moves_lower_waits`), which neither the rerun
  (`waits_rerun_le`) nor `settlePass` (`SettleWaits.waits_pass`) raises; a hold of such a task lowers it too. So at
  most as many passes as there are tasks move a task on, and the pass after the last of them is the last that changes
  anything.
- `settle_fixpoint`, `settle_again`: one more pass, or one more whole settle, with nothing between, changes nothing;
  `fixed_parts`, `settle_fixpoint_parts`: so neither the rerun nor `settlePass` changes anything there.
- `settle_repeats`: the settle is the pass repeated to its first fixpoint, at most one pass more than the tasks.
-/

namespace Workflow

namespace SettleFixpoint

open SettleFrame SettleAttest SettleRepeat SettleWaits SettleStill

set_option linter.unusedSimpArgs false

/-! ## Effects only grow; a step that emits nothing changes nothing -/

/-- `b` holds `a`'s effects and more after them (`Ext`), and is `a` or holds more effects than `a`. -/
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
  have key : ∀ Q : Stepping, Ext R Q → Q.s.tasks = R.s.tasks →
      Ext X (waitAttestation Q k) ∧ doneCount X.s.tasks ≤ doneCount (waitAttestation Q k).s.tasks ∧
        Ext R (waitAttestation Q k) ∧ doneCount R.s.tasks ≤ doneCount (waitAttestation Q k).s.tasks := by
    intro Q hQ hQt
    have hW : Ext Q (waitAttestation Q k) := (frame_waitAttestation Q k).1.2.2.2
    have hWc : doneCount (waitAttestation Q k).s.tasks = doneCount Q.s.tasks := by
      rw [waitAttestation_setTasks, doneCount_set_wait]
    have hRQ : Ext R (waitAttestation Q k) := hQ.trans hW
    refine ⟨hR.1.trans hRQ, ?_, hRQ, ?_⟩
    · rw [hWc, hQt]; exact hR.2
    · rw [hWc, hQt]; exact Nat.le_refl _
  split
  · exact key R (Ext.refl R) rfl
  · exact key _ (quiet_queue R R.s (R.s.tasks.getD k default)).1 (count_queue R R.s _)

/-- The rounds that make no task done leave the tasks as they were. -/
theorem roundsWritten_tasks_frozen : ∀ (n : Nat) (X : Stepping),
    doneCount (roundsWritten n X).s.tasks ≤ doneCount X.s.tasks → (roundsWritten n X).s.tasks = X.s.tasks
  | 0, _, _ => rfl
  | n + 1, X, hd => by
    unfold roundsWritten at hd ⊢
    by_cases hc : doneCount (SettleAttest.roundOf X.s X.s.tasks) = doneCount X.s.tasks
    · rw [if_pos hc] at hd ⊢
      rw [roundWritten_tasks]
      exact (roundOf_count X.s X.s.tasks).2 hc
    · rw [if_neg hc] at hd ⊢
      have hm := (roundsWritten_mono n (roundWritten X)).2
      rw [roundWritten_tasks] at hm
      have hlt := (roundOf_count X.s X.s.tasks).1
      exact absurd (by omega : doneCount (SettleAttest.roundOf X.s X.s.tasks) = doneCount X.s.tasks) hc

/-- The hold while a task verifies keeps the count of done tasks. -/
theorem count_waitVerifying (X : Stepping) (k : Nat) :
    doneCount (waitVerifying X k).s.tasks = doneCount X.s.tasks := by
  by_cases h : RejoinVerifyingFrame.Writes X k
  · rw [RejoinVerifyingFrame.waitVerifying_eq X k h]
    exact doneCount_set_wait X.s.tasks k WaitVerifying
  · rw [RejoinVerifyingFrame.waitVerifying_noop X k h]

/-! ## The count of tasks waiting for a verifying -/

theorem verifyingWaits_eq (ts : List Task) :
    verifyingWaits ts = ts.countP (fun t => t.wait == WaitVerifying) := by
  unfold verifyingWaits
  simp only [Id.run_pure, Id.run_bind]
  suffices ∀ n, (forIn ts n fun t r => if (t.wait == WaitVerifying) = true then pure (ForInStep.yield (r + 1))
      else pure (ForInStep.yield r) : Id Nat) = n + ts.countP (fun t => t.wait == WaitVerifying) by
    exact (this 0).trans (Nat.zero_add _)
  induction ts with
  | nil => intro n; rfl
  | cons t ts ih =>
    intro n
    rw [List.forIn_cons, List.countP_cons]
    by_cases h : (t.wait == WaitVerifying) = true
    · simp only [h, ↓reduceIte]
      show (forIn ts (n + 1) _ : Id Nat) = _
      rw [ih, Nat.add_assoc, Nat.add_comm 1]
    · simp only [h, Bool.false_eq_true, ↓reduceIte, Nat.add_zero]
      exact ih n

/-- Where each task of `b` is `a`'s, or `a`'s held waiting for a verifying, `b` holds as many done tasks as `a`. -/
theorem doneCount_held : ∀ (a b : List Task), a.length = b.length →
    (∀ i, b.getD i default = a.getD i default ∨ b.getD i default = RejoinMono.Waited (a.getD i default)) →
    doneCount b = doneCount a
  | [], [], _, _ => rfl
  | [], _ :: _, h, _ => absurd h (by simp)
  | _ :: _, [], h, _ => absurd h (by simp)
  | u :: a, v :: b, h, hi => by
    have h0 := hi 0
    simp only [List.getD_cons_zero] at h0
    have ih := doneCount_held a b (by simpa using h) fun i => by simpa using hi (i + 1)
    rw [doneCount_cons, doneCount_cons, ih]
    rcases h0 with rfl | rfl <;> rfl

/-- Where each task of `b` is `a`'s, or `a`'s held waiting for a verifying, `b` holds no fewer tasks waiting for a
verifying than `a`, and as many only where `b` is `a`. -/
theorem waits_held : ∀ (a b : List Task), a.length = b.length →
    (∀ i, b.getD i default = a.getD i default ∨ b.getD i default = RejoinMono.Waited (a.getD i default)) →
    a.countP (fun t => t.wait == WaitVerifying) ≤ b.countP (fun t => t.wait == WaitVerifying) ∧
    (b.countP (fun t => t.wait == WaitVerifying) = a.countP (fun t => t.wait == WaitVerifying) → b = a)
  | [], [], _, _ => ⟨Nat.le_refl _, fun _ => rfl⟩
  | [], _ :: _, h, _ => absurd h (by simp)
  | _ :: _, [], h, _ => absurd h (by simp)
  | u :: a, v :: b, h, hi => by
    have h0 := hi 0
    simp only [List.getD_cons_zero] at h0
    obtain ⟨ih1, ih2⟩ := waits_held a b (by simpa using h) fun i => by simpa using hi (i + 1)
    simp only [List.countP_cons]
    rcases h0 with rfl | rfl
    · exact ⟨by omega, fun he => by rw [ih2 (by omega)]⟩
    · have h1 : ((RejoinMono.Waited u).wait == WaitVerifying) = true := beq_self_eq_true _
      cases hu : (u.wait == WaitVerifying)
      · simp only [h1, ↓reduceIte, Bool.false_eq_true]
        exact ⟨by omega, fun he => absurd he (by omega)⟩
      · have hw : RejoinMono.Waited u = u := by
          have hu' : u.wait = WaitVerifying := by simpa using hu
          show { u with wait := WaitVerifying } = u
          rw [← hu']
        rw [hw]
        simp only [hu, ↓reduceIte]
        exact ⟨by omega, fun he => by rw [ih2 (by omega)]⟩

/-- A holdable task passed, or runs: it is not done. -/
theorem holdable_not_done {t : Task} (h : holdable t = true) : t.state ≠ TaskDone := by
  intro hd
  unfold holdable at h
  rw [hd] at h
  simp [TaskDone, TaskPassed, TaskRunning] at h

/-- `settlePass`'s stop test is sound: a `settlePass` that emits no effect, makes no task done and leaves the count of
tasks waiting for a verifying changes nothing. Every other write of a pass comes with an effect it emits, and a hold, of
a passed task or of one that runs and waits for its attestation, raises that count. -/
theorem pass_quiet (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hq : (settlePass x).effects.length = x.effects.length ∧ doneTasks (settlePass x).s.tasks = doneTasks x.s.tasks ∧
      verifyingWaits (settlePass x).s.tasks = verifyingWaits x.s.tasks) :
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
  obtain ⟨hqe, hqd, hqw⟩ := hq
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
      (stepAt (x.s.tasks.getD k default) (firstAttesting (x.s.tasks.getD k default))).2 = true →
        aTaskVerifies (settleAt x k).s.tasks = true := by
    intro k hk hr hok
    cases hv : aTaskVerifies (settleAt x k).s.tasks
    · obtain ⟨-, l, hl', f, hf, -⟩ := ((hgood k hk).1 hr hok).1 hv
      rw [hxe] at hl'
      have : l = [] := by
        have := congrArg List.length hl'
        rw [List.length_append] at this
        exact List.eq_nil_of_length_eq_zero (by omega)
      subst this
      exact absurd hf (List.not_mem_nil)
    · rfl
  have hnomove : ∀ k, k < n → SettleAttest.MovesOn x.s (x.s.tasks.getD k default) →
      GateRead (x.s.tasks.getD k default) ∧ ¬ GateOpensAt (settleAt x k) k := by
    intro k hk hmv
    by_cases hc : ¬ GateRead (x.s.tasks.getD k default) ∨ GateOpensAt (settleAt x k) k
    · obtain ⟨⟨l, hl', f, hf, -⟩, -⟩ := ((hgood k hk).2 hmv).1 hc
      rw [hxe] at hl'
      have : l = [] := by
        have := congrArg List.length hl'
        rw [List.length_append] at this
        exact List.eq_nil_of_length_eq_zero (by omega)
      subst this
      exact absurd hf (List.not_mem_nil)
    · simp only [not_or, Decidable.not_not] at hc
      exact ⟨hc.1, hc.2⟩
  have hstep : ∀ k, k < n → settleAt x (k + 1) = settleAt x k ∨
      (SettleAttest.MovesOn x.s (x.s.tasks.getD k default) ∧
        settleAt x (k + 1) = waitAttestation (gateRead (settleAt x k) k) k) ∨
      ((RejoinsIdle x.s (x.s.tasks.getD k default) ∨ RejoinsWaiting x.s (x.s.tasks.getD k default)) ∧
        (stepAt (x.s.tasks.getD k default) (firstAttesting (x.s.tasks.getD k default))).2 = true ∧
        settleAt x (k + 1) = waitVerifying (settleAt x k) k) := by
    intro k hk
    have hs := hsteps k hk
    unfold SettleStep at hs
    dsimp only at hs
    by_cases hr : RejoinsIdle x.s (x.s.tasks.getD k default) ∨ RejoinsWaiting x.s (x.s.tasks.getD k default)
    · cases hok : (stepAt (x.s.tasks.getD k default) (firstAttesting (x.s.tasks.getD k default))).2
      · exact Or.inl ((hs.1 hr).2 hok)
      · exact Or.inr (Or.inr ⟨hr, rfl,
          ((hs.1 hr).1 hok).trans (rejoinedFrom_verifying _ k (hnorej k hk hr hok))⟩)
    · by_cases hmv : SettleAttest.MovesOn x.s (x.s.tasks.getD k default)
      · have hms := hs.2.1 hmv
        unfold MovedStep at hms
        dsimp only at hms
        obtain ⟨hgr, hgo⟩ := hnomove k hk hmv
        exact Or.inr (Or.inl ⟨hmv, (hms.2 hgr hgo).2.2.2⟩)
      · exact Or.inl (hs.2.2 hr hmv)
  have hcount_step : ∀ k, k < n → doneCount (settleAt x k).s.tasks ≤ doneCount (settleAt x (k + 1)).s.tasks := by
    intro k hk
    rcases hstep k hk with h | ⟨-, h⟩ | ⟨-, -, h⟩
    · rw [h]; exact Nat.le_refl _
    · rw [h]; exact (held_mono _ k).2.1
    · rw [h, count_waitVerifying]; exact Nat.le_refl _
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
  have hrel : ∀ k, k ≤ n → ((settleAt x k).s.tasks.length = x.s.tasks.length ∧
      ∀ i, (settleAt x k).s.tasks.getD i default = x.s.tasks.getD i default ∨
        (i < k ∧ holdable (x.s.tasks.getD i default) = true ∧
          (settleAt x k).s.tasks.getD i default = RejoinMono.Waited (x.s.tasks.getD i default))) ∨
      doneCount x.s.tasks < doneCount (settleAt x k).s.tasks := by
    intro k hk
    induction k with
    | zero =>
      rw [settleAt_zero]
      by_cases hc : doneCount (finishAttested x).s.tasks ≤ doneCount x.s.tasks
      · have ht : (finishAttested x).s.tasks = x.s.tasks := by
          rw [finishAttested_eq] at hc ⊢
          exact roundsWritten_tasks_frozen _ x hc
        exact Or.inl ⟨by rw [ht], fun i => Or.inl (by rw [ht])⟩
      · exact Or.inr (by omega)
    | succ k ih =>
      have hk' : k < n := by omega
      have hlift : ∀ i, ((settleAt x k).s.tasks.getD i default = x.s.tasks.getD i default ∨
          (i < k ∧ holdable (x.s.tasks.getD i default) = true ∧
            (settleAt x k).s.tasks.getD i default = RejoinMono.Waited (x.s.tasks.getD i default))) →
          ((settleAt x k).s.tasks.getD i default = x.s.tasks.getD i default ∨
          (i < k + 1 ∧ holdable (x.s.tasks.getD i default) = true ∧
            (settleAt x k).s.tasks.getD i default = RejoinMono.Waited (x.s.tasks.getD i default))) :=
        fun i h => h.imp id fun h => ⟨Nat.lt_succ_of_lt h.1, h.2⟩
      rcases hstep k hk' with h | ⟨hmv, h⟩ | ⟨-, -, h⟩
      · rcases ih (by omega) with ⟨hl, hrl⟩ | hc
        · rw [h]; exact Or.inl ⟨hl, fun i => hlift i (hrl i)⟩
        · rw [h]; exact Or.inr hc
      · rcases ih (by omega) with ⟨hl, hrl⟩ | hc
        · have hcc : doneCount (settleAt x k).s.tasks = doneCount x.s.tasks :=
            doneCount_held _ _ hl.symm fun i => (hrl i).imp id fun h => h.2.2
          by_cases hR : doneCount (roundsWritten ((settleAt x k).s.tasks.length + 1) (settleAt x k)).s.tasks ≤
              doneCount (settleAt x k).s.tasks
          · have hRt := roundsWritten_tasks_frozen _ _ hR
            have hQt : (gateRead (settleAt x k) k).s.tasks = (settleAt x k).s.tasks := by
              unfold gateRead
              dsimp only
              split
              · exact hRt
              · rw [count_queue]; exact hRt
            have hck : (settleAt x k).s.tasks.getD k default = x.s.tasks.getD k default := by
              rcases hrl k with h1 | ⟨hlt, -⟩
              · exact h1
              · exact absurd hlt (Nat.lt_irrefl k)
            have hxk : { x.s.tasks.getD k default with wait := WaitAttestation } = x.s.tasks.getD k default := by
              rw [← hmv.1.2.1]
            have ht : (settleAt x (k + 1)).s.tasks = (settleAt x k).s.tasks := by
              rw [h, waitAttestation_setTasks, hQt, hck, hxk, ← hck]
              exact RejoinVerifyingFrame.set_getD_self _ _
            exact Or.inl ⟨by rw [ht]; exact hl, fun i => by rw [ht]; exact hlift i (hrl i)⟩
          · refine Or.inr ?_
            rw [h]
            have := (held_mono (settleAt x k) k).2.2.2
            omega
        · exact Or.inr (Nat.lt_of_lt_of_le hc (by rw [h]; exact (held_mono _ k).2.1))
      · rcases ih (by omega) with ⟨hl, hrl⟩ | hc
        · rw [h]
          by_cases hw : RejoinVerifyingFrame.Writes (settleAt x k) k
          · refine Or.inl ⟨by rw [RejoinVerifyingFrame.waitVerifying_length]; exact hl, fun i => ?_⟩
            by_cases hik : i = k
            · subst hik
              rw [RejoinVerifyingFrame.waitVerifying_getD_self _ _ hw]
              rcases hrl i with h1 | ⟨hlt, -⟩
              · have hp : holdable (x.s.tasks.getD i default) = true := by rw [← h1]; exact hw.1
                rw [h1]
                exact Or.inr ⟨Nat.lt_succ_self i, hp, rfl⟩
              · exact absurd hlt (Nat.lt_irrefl i)
            · rw [RejoinVerifyingFrame.waitVerifying_getD_ne _ _ _ hik]
              exact hlift i (hrl i)
          · rw [RejoinVerifyingFrame.waitVerifying_noop _ _ hw]
            exact Or.inl ⟨hl, fun i => hlift i (hrl i)⟩
        · exact Or.inr (by rw [h, count_waitVerifying]; exact hc)
  have hfinal : (settlePass x).s.tasks = x.s.tasks := by
    rcases hrel n (Nat.le_refl n) with ⟨hl, hrl⟩ | hc
    · rw [hX]
      have hw := waits_held x.s.tasks (settleAt x n).s.tasks hl.symm fun i => (hrl i).imp id fun h => h.2.2
      rw [verifyingWaits_eq, verifyingWaits_eq, hX] at hqw
      exact hw.2 hqw
    · rw [← hX, hpc] at hc
      exact absurd hc (Nat.lt_irrefl _)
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
      rcases hstep k (by omega) with h | ⟨hmv, h⟩ | ⟨hr, hok, h⟩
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
        have hQY : Ext (gateRead x k) (settleAt x (k + 1)) := by
          rw [h]; exact (frame_waitAttestation _ k).1.2.2.2
        have hGe : gateRead x k = if onMain (x.s.tasks.getD k default) = true then x
            else queueAttestationRead x x.s (x.s.tasks.getD k default) := by
          unfold gateRead
          dsimp only
          rw [hR]
        have hGx : gateRead x k = x := by
          rw [hGe] at hQY ⊢
          split
          · rfl
          · rename_i hon
            rw [if_neg hon] at hQY
            exact (quiet_queue x x.s (x.s.tasks.getD k default)).eq (Nat.le_trans hQY.le hYe)
        rw [h, hGx]
        exact waitAttestation_waiting x k hmv.1.2.1
      · rw [h, hx]
        refine RejoinVerifyingFrame.waitVerifying_noop x k fun hw => ?_
        have hG := ((hgood k (by omega)).1 hr hok).2 (hnorej k (by omega) hr hok)
        rw [hfinal] at hG
        unfold verifyingHeld at hG
        rw [if_pos hw.1] at hG
        rcases hG with hG | ⟨-, hG⟩
        · exact hw.2 (congrArg Task.wait hG)
        · exact holdable_not_done hw.1 (congrArg Task.state hG)
  rw [hX]
  exact hall n (Nat.le_refl n)

/-- A rejoin where no task verifies changes nothing or emits its attester's join. -/
theorem quiet_rejoin (x : Stepping) (n : Nat) (hv : aTaskVerifies x.s.tasks = false) :
    Quiet x (rejoinAttester x n) := by
  refine ⟨(rejoin_frame x n).1.1.2.2.2, ?_⟩
  by_cases hn : n < x.s.tasks.length
  · cases hok : (stepAt (x.s.tasks.getD n default) (firstAttesting (x.s.tasks.getD n default))).2
    · exact Or.inl (rejoin_noop x n hok)
    cases hi : implements (x.s.tasks.getD n default)
    · obtain ⟨-, l, hl, f, hf, -⟩ := rejoin_exact x n hn hi hok hv
      right
      rw [hl, List.length_append]
      have : 0 < l.length := List.length_pos_of_mem hf
      omega
    · left
      unfold rejoinAttester
      dsimp only [Id.run, pure, bind]
      generalize x.s.tasks.getD n default = T at hi ⊢
      generalize stepAt T (firstAttesting T) = p
      obtain ⟨step, ok⟩ := p
      dsimp only
      simp [hi]
  · exact Or.inl (rejoin_beyond x n (Nat.le_of_not_lt hn))

/-- The rerun of the done attesters changes nothing or emits: each task it takes, while no task verifies, is rejoined,
which asks its join. -/
theorem quiet_rerun (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) : Quiet st (rerunDone st) :=
  RerunDone.rerunDone_inv_done (Quiet st) (fun x n hx _ _ hv => hx.trans (quiet_rejoin x n hv)) st hN (Quiet.refl st)

theorem ext_pass (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) : Ext x (settlePass x) := by
  obtain ⟨-, -, -, m, hm, -⟩ := settled_pass x hN
  exact ⟨m, hm⟩

/-- **The loop's stop test is sound.** A pass of the settle (the rerun, then `settlePass`) that emits no effect, makes
no task done and leaves the count of tasks waiting for a verifying (`PassQuiet`, the test `settleRounds` stops on)
changes nothing: its input is a fixpoint. The rerun emits a `join` for each task it takes, so a quiet pass reran no
task. -/
theorem settle_pass_quiet (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (hq : PassQuiet x) :
    settlePassDone x = x := by
  obtain ⟨hqe, hqd, hqw⟩ := hq
  change (settlePass (rerunDone x)).effects.length = x.effects.length at hqe
  change doneTasks (settlePass (rerunDone x)).s.tasks = doneTasks x.s.tasks at hqd
  change verifyingWaits (settlePass (rerunDone x)).s.tasks = verifyingWaits x.s.tasks at hqw
  have hR := quiet_rerun x hN
  have hN' : ((rerunDone x).s.tasks.map (·.id)).Nodup := by rw [RerunDone.rerunDone_ids]; exact hN
  have hP := ext_pass (rerunDone x) hN'
  have hrx : rerunDone x = x := hR.eq (by have := hP.le; omega)
  change settlePass (rerunDone x) = x
  rw [hrx] at hqe hqd hqw ⊢
  exact pass_quiet x hN ⟨hqe, hqd, hqw⟩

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
    obtain ⟨-, hmo⟩ := ((hgood.2 hmv).1 hg)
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

/-- The pass after a pass whose `settlePass` moved no task changes nothing: its rerun takes nothing
(`RerunDone.still_clear`, from the input the rerun left with nothing to take, `RerunDone.rerunDone_clear`), and its
`settlePass` changes nothing (`SettleStill.pass_after_still`). -/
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
passes as there are tasks move a task on in their `settlePass` (each lowers the count of tasks waiting for their
attestation, `moves_lower_waits`, which neither the rerun, `waits_rerun_le`, nor `settlePass` raises), and the pass
after the last of them leaves a state the next pass keeps (`passDone_after_still`): its rerun takes no task and its
`settlePass` changes nothing. A later pass's rerun can take a task an earlier pass's move made one it takes; that
earlier pass moved a task, so it counts against the bound. -/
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
      have hmv : ∃ k, k < (rerunDone (passes i st)).s.tasks.length ∧
          SettleAttest.MovesOn (rerunDone (passes i st)).s ((rerunDone (passes i st)).s.tasks.getD k default) ∧
          (¬ GateRead ((rerunDone (passes i st)).s.tasks.getD k default) ∨
            GateOpensAt (settleAt (rerunDone (passes i st)) k) k) := by
        refine Classical.byContradiction fun hno => hnm fun k hk hm => ?_
        refine ⟨Classical.byContradiction fun hr => hno ⟨k, hk, hm, Or.inl hr⟩,
          fun ho => hno ⟨k, hk, hm, Or.inr ho⟩⟩
      rw [passes_succ']
      exact Nat.lt_of_lt_of_le ((moves_lower_waits _ (hNr i) (har i) (hlr i)).2 hmv) (waits_rerun_le _)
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

/-- The settle is a fixpoint of its pass: one more pass of the settle of the attestations, the rerun of the done
attesters included, with nothing between, changes nothing. -/
theorem settle_fixpoint (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    settlePassDone (settleAttestations st) = settleAttestations st := by
  unfold settleAttestations
  rcases settleRounds_stop (st.s.tasks.length + 1) st with ⟨-, h⟩ | ⟨k, hk, hq, -, h⟩
  · rw [h]; exact settle_bound st hN
  · have hNk := (passes_ids k st hN).1
    have hfix := settle_pass_quiet _ hNk hq
    rw [h, hfix, hfix]

/-- One more whole settle of the attestations, with nothing between, changes nothing. -/
theorem settle_again (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    settleAttestations (settleAttestations st) = settleAttestations st :=
  settle_of_pass_eq (settle_fixpoint st hN)

/-- At a fixpoint of the pass, each of its parts changes nothing: the rerun takes no task (it would emit a join that
`settlePass` keeps), and so `settlePass` changes nothing either. -/
theorem fixed_parts {Z : Stepping} (hN : (Z.s.tasks.map (·.id)).Nodup) (h : settlePassDone Z = Z) :
    rerunDone Z = Z ∧ settlePass Z = Z := by
  have hN' : ((rerunDone Z).s.tasks.map (·.id)).Nodup := by rw [RerunDone.rerunDone_ids]; exact hN
  have hP := ext_pass (rerunDone Z) hN'
  have he : (settlePass (rerunDone Z)).effects.length = Z.effects.length :=
    congrArg (fun x => x.effects.length) h
  have hr : rerunDone Z = Z := (quiet_rerun Z hN).eq (by have := hP.le; omega)
  refine ⟨hr, ?_⟩
  have h' : settlePass (rerunDone Z) = Z := h
  rw [hr] at h'
  exact h'

/-- The settle's result is a fixpoint of each part of its pass: the rerun takes no task, and `settlePass` changes
nothing. -/
theorem settle_fixpoint_parts (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    rerunDone (settleAttestations st) = settleAttestations st ∧
      settlePass (settleAttestations st) = settleAttestations st :=
  fixed_parts (by rw [(settled_settle st hN).2.2.1]; exact hN) (settle_fixpoint st hN)

/-- A pass that changes nothing is quiet. -/
theorem quiet_of_eq {x : Stepping} (h : settlePassDone x = x) : PassQuiet x := by
  unfold PassQuiet
  rw [h]
  exact ⟨rfl, rfl, rfl⟩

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

/-- One more settle of the attestations with nothing between changes nothing; a plant of a single pass is refuted. -/
def SettleAgainStill (settle : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → settle (settle st) = settle st

/-- **The copy's settle meets the guarantee.** -/
theorem settle_again_still : SettleAgainStill settleAttestations := fun st hN => settle_again st hN

end SettleFixpoint

/-- info: 'Workflow.SettleFixpoint.settle_pass_quiet' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.settle_pass_quiet
/-- info: 'Workflow.SettleFixpoint.moves_lower_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.moves_lower_waits
/-- info: 'Workflow.SettleFixpoint.settle_bound' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.settle_bound
/-- info: 'Workflow.SettleFixpoint.settle_fixpoint' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.settle_fixpoint
/-- info: 'Workflow.SettleFixpoint.settle_again' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.settle_again
/-- info: 'Workflow.SettleFixpoint.settle_repeats' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.settle_repeats
/-- info: 'Workflow.SettleFixpoint.settle_again_still' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.settle_again_still
/-- info: 'Workflow.SettleFixpoint.fixed_parts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.fixed_parts
/-- info: 'Workflow.SettleFixpoint.settle_fixpoint_parts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.settle_fixpoint_parts

end Workflow
