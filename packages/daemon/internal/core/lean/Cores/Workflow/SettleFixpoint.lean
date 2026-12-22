import Cores.Workflow.SettleStill
import Cores.Workflow.SettleWaits
import Cores.Workflow.SettleKeeps
import Cores.Workflow.SignOffVisit

/-!
# The settle is a fixpoint of its round

`settleAttestations` repeats its round (`attestRound`: the owner's sign-off pass, `settleSignOffs`, then the whole pass
of the attestation settle, `settlePass`: the finish, then the rejoins, the gate reads and the moves), reaching a
fixpoint in at most one round more than the task count and returning early when a round changes nothing, so that no
fact ends where one more settle with nothing between would move anything. This module proves that guarantee of the
copy:

- `settle_pass_quiet`, `round_quiet`: no effect, done task or verifying wait changes in a quiet pass or round.
  It leaves an ordinary stepping unchanged; under a member's take it can record the report.
- `settle_bound`: one pass more than the tasks reaches a fixpoint of the pass. An ordinary pass that moves no task
  leaves a state the next pass keeps (`SettleStill.pass_after_still`); a pass that moves a task lowers the number
  waiting for attestation (`moves_lower_waits`), which no pass raises. The first pass under a member's take is already
  at a fixpoint (`SettleStill.pass_after_member`).
- `settle_bound_rounds`: after the first sign-off pass, every round reduces to the attestation pass (`rounds_passes`).
- `settle_round_fixpoint`, `settle_fixpoint`, `settle_signOffs_fixpoint`, `settle_again`: the result is fixed by the
  round, the attestation pass, the sign-off pass and the whole settle.
- `settle_repeats`: the settle reaches the first fixed stepping after at most one round more than the task count.
- `waits_settle`: the tasks waiting for their attestation after the settle are as the first sign-off pass left them.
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
  rcases waitVerifying_cases X k with e | ⟨-, e⟩
  · rw [e]
  · rw [e]
    exact doneCount_set_wait X.s.tasks k WaitVerifying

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
    (∀ i, b.getD i default = a.getD i default ∨ b.getD i default = { a.getD i default with wait := WaitVerifying }) →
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
    (∀ i, b.getD i default = a.getD i default ∨ b.getD i default = { a.getD i default with wait := WaitVerifying }) →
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
    · have h1 : (({ u with wait := WaitVerifying } : Task).wait == WaitVerifying) = true := beq_self_eq_true _
      cases hu : (u.wait == WaitVerifying)
      · simp only [h1, ↓reduceIte, Bool.false_eq_true]
        exact ⟨by omega, fun he => absurd he (by omega)⟩
      · have hw : ({ u with wait := WaitVerifying } : Task) = u := by
          have hu' : u.wait = WaitVerifying := by simpa using hu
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

/-- A quiet ordinary pass changes nothing. Under a take, it can only mark the member's report as recorded.
A new verifying wait is not quiet, even when the pass emits nothing and makes no task done. -/
theorem settle_pass_quiet (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (hq : PassQuiet x) :
    match x.group with
    | none => settlePass x = x
    | some g => settlePass x = x ∨ settlePass x = { x with group := some { g with reported := true } } := by
  by_cases hg : x.s.attests = false ∨ x.s.lingers = true
  · cases ht : x.group <;> simp only [ht]
    · exact pass_idle x hg
    · exact Or.inl (pass_idle x hg)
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
  have hnorej : ∀ k, k < n → Rejoins x.s (x.s.tasks.getD k default) →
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
      (settleAt x k).group = none → GateRead (x.s.tasks.getD k default) ∧ ¬ GateOpensAt (settleAt x k) k := by
    intro k hk hmv hnone
    by_cases hc : ¬ GateRead (x.s.tasks.getD k default) ∨ GateOpensAt (settleAt x k) k
    · have htrace := (hgood k hk).2 hmv
      simp only [hnone, Option.isSome_none, Bool.false_eq_true, ↓reduceIte] at htrace
      obtain ⟨⟨l, hl', f, hf, -⟩, -⟩ := htrace.1 hc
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
      (SettleAttest.MovesOn x.s (x.s.tasks.getD k default) ∧ (settleAt x k).group = none ∧
        settleAt x (k + 1) = waitAttestation (gateRead (settleAt x k) k) k) ∨
      (Rejoins x.s (x.s.tasks.getD k default) ∧
        (stepAt (x.s.tasks.getD k default) (firstAttesting (x.s.tasks.getD k default))).2 = true ∧
        settleAt x (k + 1) = waitVerifying (settleAt x k) k) ∨
      ∃ g, (settleAt x k).group = some g ∧
        settleAt x (k + 1) = { settleAt x k with group := some { g with reported := true } } := by
    intro k hk
    have hs := hsteps k hk
    unfold SettleStep at hs
    dsimp only at hs
    by_cases hr : Rejoins x.s (x.s.tasks.getD k default)
    · cases hok : (stepAt (x.s.tasks.getD k default) (firstAttesting (x.s.tasks.getD k default))).2
      · exact Or.inl ((hs.1 hr).2 hok)
      · exact Or.inr (Or.inr (Or.inl ⟨hr, rfl,
          ((hs.1 hr).1 hok).trans (rejoinedFrom_verifying _ k (hnorej k hk hr hok))⟩))
    · by_cases hmv : SettleAttest.MovesOn x.s (x.s.tasks.getD k default)
      · have hms := hs.2.1 hmv
        cases ht : (settleAt x k).group with
        | none =>
          obtain ⟨hgr, hgo⟩ := hnomove k hk hmv ht
          simp only [MovedStep, ht] at hms
          exact Or.inr (Or.inl ⟨hmv, rfl, (hms.2 hgr hgo).2.2.2⟩)
        | some g =>
          simp only [MovedStep, ht] at hms
          exact Or.inr (Or.inr (Or.inr ⟨g, rfl, hms⟩))
      · exact Or.inl (hs.2.2 hr hmv)
  have hcount_step : ∀ k, k < n → doneCount (settleAt x k).s.tasks ≤ doneCount (settleAt x (k + 1)).s.tasks := by
    intro k hk
    rcases hstep k hk with hsame | ⟨-, -, hmove⟩ | ⟨-, -, hhold⟩ | ⟨-, -, hrecord⟩
    · rw [hsame]; exact Nat.le_refl _
    · rw [hmove]; exact (held_mono _ k).2.1
    · rw [hhold, count_waitVerifying]; exact Nat.le_refl _
    · rw [hrecord]; exact Nat.le_refl _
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
          (settleAt x k).s.tasks.getD i default = { x.s.tasks.getD i default with wait := WaitVerifying })) ∨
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
            (settleAt x k).s.tasks.getD i default = { x.s.tasks.getD i default with wait := WaitVerifying })) →
          ((settleAt x k).s.tasks.getD i default = x.s.tasks.getD i default ∨
          (i < k + 1 ∧ holdable (x.s.tasks.getD i default) = true ∧
            (settleAt x k).s.tasks.getD i default = { x.s.tasks.getD i default with wait := WaitVerifying })) :=
        fun i h => h.imp id fun h => ⟨Nat.lt_succ_of_lt h.1, h.2⟩
      rcases hstep k hk' with h | ⟨hmv, -, h⟩ | ⟨-, -, h⟩ | ⟨-, -, h⟩
      · rcases ih (by omega) with ⟨hl, hrl⟩ | hc
        · rw [h]; exact Or.inl ⟨hl, fun i => hlift i (hrl i)⟩
        · rw [h]; exact Or.inr hc
      · rcases ih (by omega) with ⟨hl, hrl⟩ | hc
        · by_cases hR : doneCount (roundsWritten ((settleAt x k).s.tasks.length + 1) (settleAt x k)).s.tasks ≤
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
              exact SettleFrame.set_getD_self _ _
            exact Or.inl ⟨by rw [ht]; exact hl, fun i => by rw [ht]; exact hlift i (hrl i)⟩
          · refine Or.inr ?_
            have hcc : doneCount (settleAt x k).s.tasks = doneCount x.s.tasks :=
              doneCount_held _ _ hl.symm fun i => (hrl i).imp id fun h => h.2.2
            rw [h]
            have := (held_mono (settleAt x k) k).2.2.2
            omega
        · exact Or.inr (Nat.lt_of_lt_of_le hc (by rw [h]; exact (held_mono _ k).2.1))
      · rcases ih (by omega) with ⟨hl, hrl⟩ | hc
        · rw [h]
          refine Or.inl ⟨(waitVerifying_tasks _ k).1.trans hl, fun i => ?_⟩
          rcases waitVerifying_getD (settleAt x k) k i with e | ⟨hik, -, hp, e⟩
          · rw [e]; exact hlift i (hrl i)
          · rw [e]
            rcases hrl i with h1 | ⟨hlt, -⟩
            · rw [h1] at hp ⊢
              exact Or.inr ⟨by omega, hp, rfl⟩
            · exact absurd hlt (by omega)
        · exact Or.inr (by rw [h, count_waitVerifying]; exact hc)
      · rcases ih (by omega) with ⟨hl, hrl⟩ | hc
        · rw [h]; exact Or.inl ⟨hl, fun i => hlift i (hrl i)⟩
        · rw [h]; exact Or.inr hc
  have hfinal : (settlePass x).s.tasks = x.s.tasks := by
    rcases hrel n (Nat.le_refl n) with ⟨hl, hrl⟩ | hc
    · rw [hX]
      have hw := waits_held x.s.tasks (settleAt x n).s.tasks hl.symm fun i => (hrl i).imp id fun h => h.2.2
      rw [verifyingWaits_eq, verifyingWaits_eq, hX] at hqw
      exact hw.2 hqw
    · rw [← hX, hpc] at hc
      exact absurd hc (Nat.lt_irrefl _)
  have hall : ∀ k, k ≤ n → settleAt x k = x ∨
      ∃ g, x.group = some g ∧ settleAt x k = { x with group := some { g with reported := true } } := by
    intro k hk
    induction k with
    | zero =>
      left
      rw [settleAt_zero, finishAttested_eq]
      refine roundsWritten_frozen _ x ?_ ?_
      · rw [← finishAttested_eq, ← settleAt_zero]; exact hlen 0 (Nat.zero_le _)
      · rw [← finishAttested_eq, ← settleAt_zero, ← hpc, hX]
        exact hcount 0 n (Nat.zero_le _) (Nat.le_refl n)
    | succ k ih =>
      have hx := ih (by omega)
      rcases hstep k (by omega) with h | ⟨hmv, hnone, h⟩ | ⟨hr, hok, h⟩ | ⟨g, ht, h⟩
      · rw [h]; exact hx
      · rcases hx with hx | ⟨g, -, hx⟩
        · left
          rw [hx] at h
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
        · rw [hx] at hnone
          cases hnone
      · have ht' : (settleAt x k).s.tasks = x.s.tasks := by
          rcases hx with e | ⟨-, -, e⟩ <;> rw [e]
        rcases waitVerifying_cases (settleAt x k) k with e | ⟨hp, -⟩
        · rw [h, e]; exact hx
        · by_cases hw : ((settleAt x k).s.tasks.getD k default).wait = WaitVerifying
          · rw [h, waitVerifying_of_not_holdable _ _ (Or.inr hw)]; exact hx
          · exfalso
            rw [ht'] at hp hw
            have hG := ((hgood k (by omega)).1 hr hok).2 (hnorej k (by omega) hr hok)
            rw [hfinal] at hG
            unfold verifyingHeld at hG
            rw [if_pos hp] at hG
            rcases hG with hG | ⟨-, hG⟩
            · exact hw (congrArg Task.wait hG)
            · exact holdable_not_done hp (congrArg Task.state hG)
      · right
        rcases hx with hx | ⟨u, hu, hx⟩
        · exact ⟨g, by rw [← hx]; exact ht, by rw [h, hx]⟩
        · have he : { u with reported := true } = g := by
            apply Option.some.inj
            exact (congrArg Stepping.group hx).symm.trans ht
          subst g
          exact ⟨u, hu, by rw [h, hx]⟩
  rw [hX]
  cases ht : x.group with
  | none =>
    rcases hall n (Nat.le_refl n) with h | ⟨g, hs, -⟩
    · exact h
    · rw [ht] at hs; cases hs
  | some g =>
    rcases hall n (Nat.le_refl n) with h | ⟨u, hu, h⟩
    · exact Or.inl h
    · rw [ht] at hu
      cases Option.some.inj hu
      exact Or.inr h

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
          (settleAt x k).group = none ∧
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
  refine ⟨h1, fun ⟨k, hk, hmv, hordinary, hg⟩ => h2 ⟨k, ?_, ?_⟩⟩
  · simp only [waiting, Bool.and_eq_true, beq_iff_eq]
    exact ⟨hmv.1.1, hmv.1.2.1⟩
  · have hL := settle_loop x hN ha hl
    have hlf : k < (finishAttested x).s.tasks.length := by
      rw [length_of_ids (whole_finishAttested x).1.2.2.1]; exact hk
    have hgood := hL.2.2.2.1 k hlf
    have htrace := hgood.2 hmv
    simp only [hordinary, Option.isSome_none, Bool.false_eq_true, ↓reduceIte] at htrace
    obtain ⟨-, hmo⟩ := htrace.1 hg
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
    have hids := (settled_pass st h).2.2.1
    have h' : ((settlePass st).s.tasks.map (·.id)).Nodup := by rw [hids]; exact h
    obtain ⟨h1, h2⟩ := passes_ids k (settlePass st) h'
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

theorem passes_attests : ∀ (k : Nat) (st : Stepping),
    (passes k st).s.attests = st.s.attests ∧ (passes k st).s.lingers = st.s.lingers
  | 0, _ => ⟨rfl, rfl⟩
  | k + 1, st => by
    obtain ⟨h1, h2⟩ := passes_attests k (settlePass st)
    obtain ⟨h3, h4⟩ := pass_attests st
    exact ⟨h1.trans h3, h2.trans h4⟩

/-- From a fixpoint, every later pass stays there. -/
theorem passes_fixed {st : Stepping} {k : Nat} (h : settlePass (passes k st) = passes k st) :
    ∀ j, k ≤ j → passes j st = passes k st := by
  intro j hj
  induction j with
  | zero => rw [Nat.le_zero.mp hj]
  | succ j ih =>
    rcases Nat.lt_or_eq_of_le hj with h' | h'
    · rw [passes_succ', ih (by omega), h]
    · rw [h']

/-- One pass more than the tasks reaches a fixpoint. An ordinary move lowers the task wait count; the first
pass whose moves only record a member's report leaves a state the next pass keeps. -/
theorem settle_bound (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    settlePass (passes (st.s.tasks.length + 1) st) = passes (st.s.tasks.length + 1) st := by
  by_cases hg : st.s.attests = false ∨ st.s.lingers = true
  · have h0 : settlePass (passes 0 st) = passes 0 st := pass_idle st hg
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
  by_cases htake : st.group ≠ none
  · cases hg : st.group with
    | none => exact (htake hg).elim
    | some g =>
      have hfix : settlePass (passes 1 st) = passes 1 st := by
        rw [passes_succ']
        exact pass_after_member st hN ha hl hg
      rw [passes_fixed hfix _ (by omega)]
      exact hfix
  have hnone : st.group = none := Classical.byContradiction htake
  have hserial : ∀ i, (passes i st).group = none := by
    intro i
    induction i with
    | zero => exact hnone
    | succ i ih =>
      rw [passes_succ']
      exact settlePass_no_take _ ih
  by_cases hex : ∃ i, i ≤ st.s.tasks.length ∧ NoMove (passes i st)
  · obtain ⟨i, hi, hnm⟩ := hex
    have hfix : settlePass (passes (i + 1) st) = passes (i + 1) st := by
      rw [passes_succ']
      exact pass_after_still _ (hNi i) (hai i) (hli i) hnm
    rw [passes_fixed hfix _ (by omega)]
    exact hfix
  · have hdec : ∀ i, i ≤ st.s.tasks.length →
        waitCount (passes (i + 1) st).s.tasks < waitCount (passes i st).s.tasks := by
      intro i hi
      have hnm : ¬ NoMove (passes i st) := fun h => hex ⟨i, hi, h⟩
      unfold NoMove at hnm
      have hmv : ∃ k, k < (passes i st).s.tasks.length ∧
          SettleAttest.MovesOn (passes i st).s ((passes i st).s.tasks.getD k default) ∧
          (¬ GateRead ((passes i st).s.tasks.getD k default) ∨ GateOpensAt (settleAt (passes i st) k) k) := by
        refine Classical.byContradiction fun hno => hnm fun k hk hm => ?_
        refine ⟨Classical.byContradiction fun hr => hno ⟨k, hk, hm, Or.inl hr⟩,
          fun ho => hno ⟨k, hk, hm, Or.inr ho⟩⟩
      rw [passes_succ']
      obtain ⟨k, hk, hmove, hgate⟩ := hmv
      exact (moves_lower_waits _ (hNi i) (hai i) (hli i)).2
        ⟨k, hk, hmove, settleAt_no_take _ k (hserial i), hgate⟩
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

private theorem quietOutputFixed (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (hq : PassQuiet x) :
    settlePass (settlePass x) = settlePass x := by
  cases hg : x.group with
  | none =>
    have hx : settlePass x = x := by simpa only [hg] using settle_pass_quiet x hN hq
    exact congrArg settlePass hx
  | some g =>
    by_cases hi : x.s.attests = false ∨ x.s.lingers = true
    · exact congrArg settlePass (pass_idle x hi)
    · have ha : x.s.attests = true := by
        cases he : x.s.attests
        · exact (hi (Or.inl he)).elim
        · rfl
      have hl : x.s.lingers = false := by
        cases he : x.s.lingers
        · rfl
        · exact (hi (Or.inr he)).elim
      exact pass_after_member x hN ha hl hg

/-! ## The rounds: the pass of the attestation settle and the owner's sign-off pass -/

/-- Outside a member's take, a move of a task not waiting for attestation emits an `end_step`, even when the gate
holds it. -/
theorem moveOn_emits (st : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup)
    (hw : (st.s.tasks.getD j default).wait ≠ WaitAttestation) (hg : st.group = none) :
    ∃ l, l ≠ [] ∧ (moveOn st j c n w).effects = st.effects ++ l := by
  obtain ⟨hF, -⟩ := passAttested_frame st j
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  simp only [hg]
  generalize passAttested st j = p at hF ⊢
  obtain ⟨held, st1⟩ := p
  cases held
  · simp only [Bool.false_eq_true, ↓reduceIte]
    generalize hT : st1.s.tasks.getD j default = T
    have hM := same_mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted
    generalize mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted = st2 at hM ⊢
    have hF2 := hF.trans (hM.whole.frame j)
    have hT2 : st2.s.tasks.getD j default = T := by rw [hM.1, hT]
    have hl1 : j < st2.s.tasks.length := by rw [hM.1, hF.1.length]; exact hj
    have hN1 : (st2.s.tasks.map (·.id)).Nodup := by rw [hM.1, hF.1.2.2.1]; exact hN
    split
    · have hX := (hF2.trans ((same_forgetRunningAgent st2 T.id).whole.frame j)).trans
        ((frame_set _ j { T with state := doneState st2.s T } (by rw [forgetRunningAgent_tasks, hT2])).same
          (same_tellEnded _ n))
      obtain ⟨-, l, hl, f, hf, -⟩ := end_frame_worked hX w
      exact ⟨l, List.ne_nil_of_mem hf, hl⟩
    · have hY := hF2.trans (frame_set st2 j { T with «at» := T.«at» + 1 } (by rw [hT2]))
      have hN2 : ((putTask st2.s.tasks j { T with «at» := T.«at» + 1 }).map (·.id)).Nodup := by
        rw [putTask, map_id_set (by rw [hT2])]; exact hN1
      have hti : taskIndex ({ st2 with s.tasks := putTask st2.s.tasks j { T with «at» := T.«at» + 1 } } :
          Stepping).s.tasks ({ T with «at» := T.«at» + 1 } : Task).id = (j, true) := by
        have hl2 : j < (putTask st2.s.tasks j { T with «at» := T.«at» + 1 }).length := by
          simpa [putTask] using hl1
        have := taskIndex_nodup hN2 hl2
        simp only [putTask, getD_set_self hl1] at this ⊢
        exact this
      have hE := frame_enter { st2 with s.tasks := putTask st2.s.tasks j { T with «at» := T.«at» + 1 } }
        { T with «at» := T.«at» + 1 } false c "" n (by rw [hti]) hN2
      rw [hti] at hE
      obtain ⟨-, l, hl, f, hf, -⟩ := end_frame_worked (hY.trans hE) w
      exact ⟨l, List.ne_nil_of_mem hf, hl⟩
  · simp only [↓reduceIte]
    split
    · obtain ⟨-, l, hl, f, hf, -⟩ := end_frame_worked hF w
      exact ⟨l, List.ne_nil_of_mem hf, hl⟩
    · rename_i hc
      exact absurd (by simpa using hc) hw

theorem length_lt_of_ne_nil {a l : List Effect} (h : l ≠ []) : a.length < (a ++ l).length := by
  obtain ⟨g, l', rfl⟩ := List.exists_cons_of_ne_nil h
  simp

/-- The sign-off pass's move of a task signed off emits an effect, and the mark of the accepted place keeps the
effects before it. -/
theorem quiet_signOffMove {b : Stepping} {ti : Nat} {t : Task} (hlt : ti < b.s.tasks.length)
    (hN : (b.s.tasks.map (·.id)).Nodup) (hcur : b.s.tasks.getD ti default = t) (hs : signedOff b.s t = true)
    (c : Handoff) (w : StepRecord) (p : Phase) (hg : b.group = none) :
    Quiet b (acceptedMove p t b.effects.length (moveOn b ti c default w)) := by
  have hw : (b.s.tasks.getD ti default).wait ≠ WaitAttestation := by
    rw [hcur, (atAcceptance_of_signedOff hs).2.1]
    decide
  obtain ⟨l, hne, hl⟩ := moveOn_emits b ti c default w hlt hN hw hg
  rcases acceptedMove_cases p t b.effects.length (moveOn b ti c default w) with e | ⟨-, e⟩ <;> rw [e]
  · exact ⟨⟨l, hl⟩, Or.inr (by rw [hl]; exact length_lt_of_ne_nil hne)⟩
  · refine ⟨⟨markAccepted l (b.effects.length - b.effects.length) t.id (t.«at» - 1), ?_⟩, Or.inr ?_⟩
    · show markAccepted (moveOn b ti c default w).effects b.effects.length t.id (t.«at» - 1) = _
      rw [hl, markAccepted_append_le _ _ _ (Nat.le_refl _)]
    · show b.effects.length < (markAccepted (moveOn b ti c default w).effects b.effects.length t.id (t.«at» - 1)).length
      rw [markAccepted_length, hl]
      exact length_lt_of_ne_nil hne

/-- On an ordinary stepping the owner's sign-off pass changes nothing or emits more. -/
theorem quiet_signOffs (y : Stepping) (hN : (y.s.tasks.map (·.id)).Nodup) (hg : y.group = none) :
    Quiet y (settleSignOffs y) :=
  (SignOffRest.settleSignOffs_signed (fun b => b.group = none ∧ Quiet y b)
    (fun b ti _ ⟨hgroup, hb⟩ hlt hNb hcur hs => by
      refine ⟨?_, hb.trans (quiet_signOffMove hlt hNb hcur hs _ _ _ hgroup)⟩
      rw [acceptedMove_eq]
      exact moveOn_no_take b ti _ _ _ hgroup) y hN ⟨hg, Quiet.refl y⟩).2

private theorem signOffs_member (x : Stepping) {g : GroupTake} (hg : x.group = some g) :
    (settleSignOffs x = x ∧ SignOffVisit.SignIdle x.s) ∨
      settleSignOffs x = { x with group := some { g with reported := true } } := by
  let marked : Stepping := { x with group := some { g with reported := true } }
  unfold settleSignOffs
  dsimp only [Id.run, pure, bind]
  split
  · exact Or.inl ⟨rfl, Or.inl (by assumption)⟩
  rw [Std.Legacy.Range.forIn_eq_forIn_range']
  have hlen : (List.range' [0:x.s.tasks.length].start [0:x.s.tasks.length].size
      [0:x.s.tasks.length].step).length = x.s.tasks.length := by simp [Std.Legacy.Range.size]
  refine SignOffRest.forIn_pos_of (List.range' [0:x.s.tasks.length].start [0:x.s.tasks.length].size
    [0:x.s.tasks.length].step) x _
    (fun k z => (z = x ∧ ∀ i < k, signedOff x.s (x.s.tasks.getD i default) = false) ∨ z = marked)
    (fun z => (z = x ∧ SignOffVisit.SignIdle x.s) ∨ z = marked)
    (Or.inl ⟨rfl, fun _ hi => (Nat.not_lt_zero _ hi).elim⟩) ?_ ?_
  · intro k hk z hz
    have hi : (List.range' [0:x.s.tasks.length].start [0:x.s.tasks.length].size
        [0:x.s.tasks.length].step).getD k default = k := by
      rw [SignOffRest.getD_range' hk]
      simp
    rw [hi]
    rcases hz with ⟨rfl, hnone⟩ | rfl
    · try dsimp only
      split
      · rename_i hskip
        refine ⟨_, rfl, Or.inl ⟨rfl, fun i hi => ?_⟩⟩
        rcases Nat.lt_succ_iff_lt_or_eq.mp hi with hi | rfl
        · exact hnone i hi
        · simpa using hskip
      · exact ⟨_, rfl, Or.inr (acceptedMove_group x k _ default _ _ _ hg)⟩
    · try dsimp only
      split
      · exact ⟨_, rfl, Or.inr rfl⟩
      · exact ⟨_, rfl, Or.inr (acceptedMove_group marked k _ default _ _ _ rfl)⟩
  · intro z hz
    rcases hz with ⟨rfl, hs⟩ | hm
    · exact Or.inl ⟨rfl, Or.inr (fun i hi => hs i (by rw [hlen]; exact hi))⟩
    · exact Or.inr hm

private theorem signOffs_reported (x : Stepping) {g : GroupTake} (hg : x.group = some g) (hr : g.reported = true) :
    settleSignOffs x = x := by
  rcases signOffs_member x hg with ⟨h, -⟩ | h
  · exact h
  · have he : { g with reported := true } = g := by cases g; simp_all
    rw [h, he]
    cases x
    simp_all

/-- A pass of the attestation settle only adds effects. -/
theorem ext_pass (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) : Ext x (settlePass x) := by
  obtain ⟨-, -, -, m, hm, -⟩ := settled_pass x hN
  exact ⟨m, hm⟩

/-- A quiet round leaves an ordinary stepping unchanged. Under a member's take it can mark the report recorded. -/
theorem round_quiet (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (hq : RoundQuiet x) :
    match x.group with
    | none => attestRound x = x
    | some g => attestRound x = x ∨ attestRound x = { x with group := some { g with reported := true } } := by
  have hSN : ((settleSignOffs x).s.tasks.map (·.id)).Nodup := by
    rw [SignOffRest.settleSignOffs_ids x hN]; exact hN
  have hP := ext_pass (settleSignOffs x) hSN
  unfold RoundQuiet at hq
  rw [attestRound_eq] at hq ⊢
  cases hg : x.group
  · have h1 : settleSignOffs x = x := (quiet_signOffs x hN hg).eq (by
      have hlen := hq.1
      have hle := hP.le
      omega)
    rw [h1] at hq ⊢
    simpa only [hg] using settle_pass_quiet x hN hq
  · rename_i g
    rcases signOffs_member x hg with ⟨h1, -⟩ | h1
    · rw [h1] at hq ⊢
      simpa only [hg] using settle_pass_quiet x hN hq
    · rw [h1] at hq ⊢
      have he := settle_pass_quiet { x with group := some { g with reported := true } } hN hq
      rcases he with hm | hm
      · exact Or.inr hm
      · exact Or.inr hm

/-- A stepping the round leaves is left by each of its passes: the sign-off pass only adds effects, the pass after it
too, and neither added any. -/
theorem fixed_both (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (h : attestRound x = x) :
    settleSignOffs x = x ∧ settlePass x = x := by
  have h1 : settleSignOffs x = x := by
    cases hg : x.group
    · have hSN : ((settleSignOffs x).s.tasks.map (·.id)).Nodup := by
        rw [SignOffRest.settleSignOffs_ids x hN]; exact hN
      have hl := (ext_pass (settleSignOffs x) hSN).le
      rw [← attestRound_eq, h] at hl
      exact (quiet_signOffs x hN hg).eq hl
    · rename_i g
      rcases signOffs_member x hg with ⟨he, -⟩ | he
      · exact he
      · have hm := settlePass_reported (settleSignOffs x) { g with reported := true }
          (by rw [he]) rfl
        rw [← attestRound_eq, h, hg] at hm
        have hr : g.reported = true := congrArg GroupTake.reported (Option.some.inj hm)
        exact signOffs_reported x hg hr
  refine ⟨h1, ?_⟩
  have := h
  rw [attestRound_eq, h1] at this
  exact this

/-- The rounds keep the tasks' ids. -/
theorem rounds_ids : ∀ (k : Nat) (st : Stepping), (st.s.tasks.map (·.id)).Nodup →
    ((rounds k st).s.tasks.map (·.id)).Nodup ∧ (rounds k st).s.tasks.map (·.id) = st.s.tasks.map (·.id)
  | 0, _, h => ⟨h, rfl⟩
  | k + 1, st, h => by
    have hids := SignOffRest.attestRound_ids st h
    have h' : ((attestRound st).s.tasks.map (·.id)).Nodup := by rw [hids]; exact h
    obtain ⟨h1, h2⟩ := rounds_ids k (attestRound st) h'
    exact ⟨h1, h2.trans hids⟩

/-- The sign-off pass is idle when its holds or task rows prevent a move, or the member's take is already recorded. -/
def SignIdle (x : Stepping) : Prop :=
  SignOffVisit.SignIdle x.s ∨ ∃ g, x.group = some g ∧ g.reported = true

theorem signIdle_id {x : Stepping} (h : SignIdle x) : settleSignOffs x = x := by
  rcases h with (hi | hn) | ⟨g, hg, hr⟩
  · exact SignOffRest.settleSignOffs_idle x hi
  · exact SignOffRest.settleSignOffs_none x hn
  · exact signOffs_reported x hg hr

/-- The first sign-off pass either settles the signed tasks or records the held group take. -/
theorem signIdle_signOffs (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) : SignIdle (settleSignOffs x) := by
  cases hg : x.group
  · cases hb : (x.s.lingers || signOffHeld x.s)
    · exact Or.inl (Or.inr (by first
          | exact SignOffVisit.settleSignOffs_noSigned x hN hb hg
          | exact SignOffVisit.settleSignOffs_noSigned x hN hb))
    · rw [SignOffRest.settleSignOffs_idle x hb]
      exact Or.inl (Or.inl hb)
  · rcases signOffs_member x hg with ⟨h, hi⟩ | h
    · rw [h]; exact Or.inl hi
    · rw [h]; exact Or.inr ⟨_, rfl, rfl⟩

/-- The attestation pass does not create a new sign-off or unset an already recorded member take. -/
theorem signIdle_pass (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup) (h : SignIdle x) :
    SignIdle (settlePass x) := by
  rcases h with (hi | hn) | ⟨g, hg, hr⟩
  · left; left
    obtain ⟨hl, hh⟩ := SignOffVisit.settlePass_holds x
    rwa [hl, hh]
  · exact Or.inl (Or.inr (SignOffVisit.settlePass_noSigned x hN hn))
  · exact Or.inr ⟨g, settlePass_reported x g hg hr, hr⟩

private theorem round_quiet_output_fixed (x : Stepping) (hN : (x.s.tasks.map (·.id)).Nodup)
    (hq : RoundQuiet x) : attestRound (attestRound x) = attestRound x := by
  have hSN : ((settleSignOffs x).s.tasks.map (·.id)).Nodup := by
    rw [SignOffRest.settleSignOffs_ids x hN]; exact hN
  have hquiet : PassQuiet (settleSignOffs x) := by
    have hcase : settleSignOffs x = x ∨
        ∃ g, settleSignOffs x = { x with group := some { g with reported := true } } := by
      cases hg : x.group
      · have hl := (ext_pass (settleSignOffs x) hSN).le
        rw [← attestRound_eq, hq.1] at hl
        exact Or.inl ((quiet_signOffs x hN hg).eq hl)
      · rcases signOffs_member x hg with ⟨h, -⟩ | h
        · exact Or.inl h
        · exact Or.inr ⟨_, h⟩
    unfold PassQuiet
    rw [← attestRound_eq, hq.1, hq.2.1, hq.2.2]
    rcases hcase with h | ⟨g, h⟩ <;> rw [h] <;> exact ⟨rfl, rfl, rfl⟩
  have hi := signIdle_pass _ hSN (signIdle_signOffs x hN)
  rw [attestRound_eq x, attestRound_eq, signIdle_id hi]
  exact quietOutputFixed _ hSN hquiet

/-- From the first sign-off pass on, the rounds are the passes alone: the round `k + 1` from `X0` is the pass `k + 1`
from `settleSignOffs X0`, and each of those passes leaves `SignIdle`. -/
theorem rounds_passes (X0 : Stepping) (hN : (X0.s.tasks.map (·.id)).Nodup) :
    ∀ k, rounds (k + 1) X0 = passes (k + 1) (settleSignOffs X0) ∧ SignIdle (passes (k + 1) (settleSignOffs X0)) := by
  have hYN : ((settleSignOffs X0).s.tasks.map (·.id)).Nodup := by
    rw [SignOffRest.settleSignOffs_ids X0 hN]; exact hN
  have hidle : ∀ j, SignIdle (passes j (settleSignOffs X0)) := by
    intro j
    induction j with
    | zero => exact signIdle_signOffs X0 hN
    | succ j ih =>
      rw [passes_succ']
      exact signIdle_pass _ (passes_ids j _ hYN).1 ih
  intro k
  refine ⟨?_, hidle (k + 1)⟩
  induction k with
  | zero =>
    show attestRound X0 = passes 1 (settleSignOffs X0)
    rw [attestRound_eq]
    rfl
  | succ k ih =>
    rw [rounds_succ', ih, attestRound_eq, signIdle_id (hidle (k + 1)), ← passes_succ']

/-- **The bound.** One round more than the tasks reaches a fixpoint of the round: the first round's sign-off pass moves
every task signed off, and no later pass makes a task stand signed off (`rounds_passes`), so the rounds are then the
passes from the stepping that sign-off pass left, which one pass more than the tasks takes to a fixpoint
(`settle_bound`). -/
theorem settle_bound_rounds (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    attestRound (rounds (st.s.tasks.length + 1) st) = rounds (st.s.tasks.length + 1) st := by
  have hYN : ((settleSignOffs st).s.tasks.map (·.id)).Nodup := by
    rw [SignOffRest.settleSignOffs_ids st hN]; exact hN
  have hlen : (settleSignOffs st).s.tasks.length = st.s.tasks.length :=
    length_of_ids (SignOffRest.settleSignOffs_ids st hN)
  obtain ⟨he, hi⟩ := rounds_passes st hN st.s.tasks.length
  rw [he, attestRound_eq, signIdle_id hi]
  have hb := settle_bound (settleSignOffs st) hYN
  rw [hlen] at hb
  exact hb

/-- **The settle is a fixpoint of its round**: one more round of the settle of the attestations, with nothing between,
changes nothing. -/
theorem settle_round_fixpoint (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    attestRound (settleAttestations st) = settleAttestations st := by
  unfold settleAttestations
  rcases settleRounds_stop (st.s.tasks.length + 1) st with ⟨-, h⟩ | ⟨k, hk, hq, -, h⟩
  · rw [h]; exact settle_bound_rounds st hN
  · rw [h]
    exact round_quiet_output_fixed _ (rounds_ids k st hN).1 hq

/-- The settle is a fixpoint of its pass: one more pass of the settle of the attestations, with nothing between,
changes nothing. -/
theorem settle_fixpoint (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    settlePass (settleAttestations st) = settleAttestations st :=
  (fixed_both _ (by rw [(SettleFrame.settled_settle st hN).2.2.1]; exact hN) (settle_round_fixpoint st hN)).2

/-- The settle is a fixpoint of the owner's sign-off pass too. -/
theorem settle_signOffs_fixpoint (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    settleSignOffs (settleAttestations st) = settleAttestations st :=
  (fixed_both _ (by rw [(SettleFrame.settled_settle st hN).2.2.1]; exact hN) (settle_round_fixpoint st hN)).1

/-- One more whole settle of the attestations, with nothing between, changes nothing. -/
theorem settle_again (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    settleAttestations (settleAttestations st) = settleAttestations st :=
  settle_of_round_eq (settle_round_fixpoint st hN)

/-- A pass that changes nothing is quiet. -/
theorem quiet_of_eq {x : Stepping} (h : settlePass x = x) : PassQuiet x := by
  unfold PassQuiet
  rw [h]
  exact ⟨rfl, rfl, rfl⟩

/-- A round that changes nothing is quiet. -/
theorem round_quiet_of_eq {x : Stepping} (h : attestRound x = x) : RoundQuiet x := by
  unfold RoundQuiet
  rw [h]
  exact ⟨rfl, rfl, rfl⟩

/-- **The settle, whole**: the round repeated from `st` to its first fixpoint, which at most one round more than the
tasks reaches. With `settle_moves`, which states each pass, and the sign-off pass's rule, this states what the settle
does. -/
theorem settle_repeats (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    ∃ k, k ≤ st.s.tasks.length + 1 ∧ settleAttestations st = rounds k st ∧
      (∀ i, i < k → rounds (i + 1) st ≠ rounds i st) ∧ attestRound (rounds k st) = rounds k st := by
  unfold settleAttestations
  rcases settleRounds_stop (st.s.tasks.length + 1) st with ⟨hnq, h⟩ | ⟨k, hk, hq, hfirst, h⟩
  · refine ⟨st.s.tasks.length + 1, Nat.le_refl _, h, fun i hi he => hnq i hi ?_, settle_bound_rounds st hN⟩
    rw [rounds_succ'] at he
    exact round_quiet_of_eq he
  · by_cases he : attestRound (rounds k st) = rounds k st
    · refine ⟨k, by omega, by rw [h, he], fun i hi hiEq => hfirst i hi ?_, he⟩
      rw [rounds_succ'] at hiEq
      exact round_quiet_of_eq hiEq
    · refine ⟨k + 1, by omega, by rw [h, rounds_succ'], fun i hi hiEq => ?_, ?_⟩
      · rw [rounds_succ'] at hiEq
        rcases Nat.lt_or_eq_of_le (Nat.le_of_lt_succ hi) with hi | rfl
        · exact hfirst i hi (round_quiet_of_eq hiEq)
        · exact he hiEq
      · rw [rounds_succ']
        exact round_quiet_output_fixed _ (rounds_ids k st hN).1 hq

/-- The tasks that run and wait for their attestation after the settle are as the first round's sign-off pass left
them: from that sign-off pass on the rounds are the passes alone (`rounds_passes`), and no pass makes a task wait
(`waits_pass`). The sign-off pass itself can: a task it moves that merges waits for its attestation at the gate. -/
theorem waits_settle (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) :
    Waits (settleSignOffs st) (settleAttestations st) := by
  have hYN : ((settleSignOffs st).s.tasks.map (·.id)).Nodup := by
    rw [SignOffRest.settleSignOffs_ids st hN]; exact hN
  have hW : ∀ j, Waits (settleSignOffs st) (passes j (settleSignOffs st)) := by
    intro j
    induction j with
    | zero => intro i _ _; rfl
    | succ j ih =>
      rw [passes_succ']
      intro i hr hw
      have h1 := waits_pass _ (passes_ids j _ hYN).1 i hr hw
      rw [h1] at hr hw ⊢
      exact ih i hr hw
  obtain ⟨k, -, he, -, hfix⟩ := settle_repeats st hN
  rw [he]
  cases k with
  | zero =>
    have h1 : settleSignOffs st = st := (fixed_both st hN hfix).1
    show Waits (settleSignOffs st) st
    rw [h1]
    intro i _ _
    rfl
  | succ k =>
    rw [(rounds_passes st hN k).1]
    exact hW (k + 1)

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
/-- info: 'Workflow.SettleFixpoint.round_quiet' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.round_quiet
/-- info: 'Workflow.SettleFixpoint.rounds_passes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.rounds_passes
/-- info: 'Workflow.SettleFixpoint.settle_bound_rounds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.settle_bound_rounds
/-- info: 'Workflow.SettleFixpoint.settle_round_fixpoint' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.settle_round_fixpoint
/--
info: 'Workflow.SettleFixpoint.settle_signOffs_fixpoint' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms SettleFixpoint.settle_signOffs_fixpoint
/-- info: 'Workflow.SettleFixpoint.waits_settle' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.waits_settle
/-- info: 'Workflow.SettleFixpoint.settle_fixpoint' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.settle_fixpoint
/-- info: 'Workflow.SettleFixpoint.settle_again' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.settle_again
/-- info: 'Workflow.SettleFixpoint.settle_repeats' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.settle_repeats
/-- info: 'Workflow.SettleFixpoint.settle_again_still' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms SettleFixpoint.settle_again_still

end Workflow
