import Cores.Workflow.C5Frames
import Cores.Workflow.C5Reach
import Cores.Workflow.AgentWaitRules
import Cores.Workflow.PullRequestMergeWitness
import Cores.Workflow.Rows.InputsOf
import Cores.Workflow.EntryZeroRuns
import Cores.Workflow.ProgressReportFrame
import Cores.Workflow.SettleWaits

/-!
# What the testing decision writes and what its moves leave, for C5

The steps of the testing decision and of the `testing` event, read task by task, which `C5Testing.lean` reads: what a
decision that moves nothing writes (`QReach`), whether a decision moves a task (`decideTesting_flag`,
`testingEventStep_flag`), the event's decisions pass by pass (`testingDecisions_inv`), the rows a move of another task
leaves (`RowsOf`), and what it leaves of the task at another index (`Kept`).
-/

namespace Workflow

set_option linter.unusedSimpArgs false

variable {s : State} {e : Event} {A : List Applied}

theorem returnAttested_false {st : Stepping} {ti : Nat} {c : Handoff}
    (h : (returnAttested st ti c).1 = false) : (returnAttested st ti c).2 = st := by
  revert h
  unfold returnAttested
  simp only [Id.run_bind, Id.run_pure]
  split
  · intro _; rfl
  · split
    · intro _; rfl
    · intro h; simp at h

/-! ### What the testing decision and the `testing` event write

The `testing` event decides each task in turn (`testingDecisions`), so a decision after the first reads a stepping
earlier decisions wrote. `Kept` says what a move of one task leaves of every other: the same task with its rows, a
task that does not run or waits, or an input a failed attestation returned to its last implementation. `QReach` says
what a decision that moves nothing writes. -/

namespace C5Testing

/-- `b` is `a` but for its told marks, its pending bounds and its effect counter. -/
def QState (a b : State) : Prop :=
  ∃ (told : List Told) (wb : List TestingWait) (le : Core.EffectID),
    b = { a with told, waitBounds := wb, lastEffect := le }

theorem QState.refl (a : State) : QState a a := ⟨a.told, a.waitBounds, a.lastEffect, rfl⟩

theorem QState.trans {a b c : State} (h1 : QState a b) (h2 : QState b c) : QState a c := by
  obtain ⟨t1, w1, l1, rfl⟩ := h1
  obtain ⟨t2, w2, l2, rfl⟩ := h2
  exact ⟨t2, w2, l2, rfl⟩

/-- `b` is `a` after the writes of a testing decision that moves nothing: effects of the decision's kinds
(`TestingFrame.DecisionKind`), told marks and pending bounds. -/
inductive QReach (a : Stepping) : Stepping → Prop
  | refl : QReach a a
  | emit {b : Stepping} (f : Effect) : TestingFrame.DecisionKind f.kind → QReach a b → QReach a (emit b f).2
  | told {b : Stepping} (l : List Told) : QReach a b → QReach a { b with s.told := l }
  | bounds {b : Stepping} (l : List TestingWait) : QReach a b → QReach a { b with s.waitBounds := l }

theorem QReach.qstate {a b : Stepping} (h : QReach a b) : QState a.s b.s := by
  induction h with
  | refl => exact QState.refl _
  | emit f _ _ ih => exact ih.trans ⟨_, _, _, rfl⟩
  | told l _ ih => exact ih.trans ⟨l, _, _, rfl⟩
  | bounds l _ ih => exact ih.trans ⟨_, l, _, rfl⟩

/-- A property each write of `QReach` keeps holds of every stepping it reaches. -/
theorem QReach.keeps {a b : Stepping} {K : Stepping → Prop} (h : QReach a b)
    (he : ∀ q f, TestingFrame.DecisionKind f.kind → K q → K (Workflow.emit q f).2)
    (ht : ∀ (q : Stepping) l, K q → K { q with s.told := l })
    (hb : ∀ (q : Stepping) l, K q → K { q with s.waitBounds := l }) (ha : K a) : K b := by
  induction h with
  | refl => exact ha
  | emit f hf _ ih => exact he _ f hf ih
  | told l _ ih => exact ht _ l ih
  | bounds l _ ih => exact hb _ l ih

theorem qr_tellTestingWait {a b : Stepping} (h : QReach a b) (t : Task) (row : Row) (m : TestingMove) :
    QReach a (tellTestingWait b t row m) := by
  unfold tellTestingWait
  exact QReach.emit _ (Or.inl rfl) h

theorem qr_tellTestingBoundOnce {a b : Stepping} (h : QReach a b) (t : Task) (row : Row) (entry : Run)
    (m : TestingMove) : QReach a (tellTestingBoundOnce b t row entry m) := by
  unfold tellTestingBoundOnce
  try dsimp only
  split
  · exact h
  · exact qr_tellTestingWait (QReach.told _ h) _ _ _

theorem qr_askTestingBound {a b : Stepping} (h : QReach a b) (w : TestingWait) : QReach a (askTestingBound b w) := by
  unfold askTestingBound
  exact QReach.bounds _ (QReach.emit _ (Or.inr (Or.inr rfl)) h)

theorem qr_testingWaits {a b : Stepping} (h : QReach a b) (t : Task) (row : Row) (entry : Run) (cause : String)
    (m : TestingMove) : QReach a (testingWaits b t row entry cause m) := by
  unfold testingWaits
  repeat' split
  all_goals first
    | exact h
    | exact qr_tellTestingWait h _ _ _
    | exact qr_tellTestingBoundOnce h _ _ _ _

theorem qr_tellTestingOnMain {a b : Stepping} (h : QReach a b) (t : Task) (row : Row) (entry : Run)
    (m : TestingMove) (failed : List String) : QReach a (tellTestingOnMain b t row entry m failed) := by
  unfold tellTestingOnMain
  try dsimp only
  split
  · exact h
  · exact QReach.emit _ (Or.inl rfl) (QReach.told _ h)

/-- The testing decision of the task at `ti` of `st` moves it (`C5Frames.TestingMovesAt`). -/
abbrev MovesAt (st : Stepping) (ti : Nat) : Prop := C5Frames.TestingMovesAt st (st.s.tasks.getD ti default)

/-- The event's wait names the report of the task at `ti` of `st` (`C5Frames.TestingWaitIs`). -/
abbrev WaitMatches (st : Stepping) (ti : Nat) (e : TestingEvent) : Prop :=
  C5Frames.TestingWaitIs e st.s (st.s.tasks.getD ti default)

theorem pair_ite {P : Bool × Stepping → Prop} {c : Prop} [Decidable c] {a b : Id (Bool × Stepping)}
    (ha : c → P (Id.run a)) (hb : ¬ c → P (Id.run b)) : P (Id.run (if c then a else b)) := by
  by_cases hc : c
  · rw [if_pos hc]; exact ha hc
  · rw [if_neg hc]; exact hb hc

theorem leaf {st X : Stepping} {ti : Nat} {b : Bool} (h1 : b = true → MovesAt st ti)
    (h2 : b = false → QReach st X) :
    ((pure (b, X) : Id (Bool × Stepping)).run.1 = true → MovesAt st ti) ∧
      ((pure (b, X) : Id (Bool × Stepping)).run.1 = false → QReach st (pure (b, X) : Id (Bool × Stepping)).run.2) :=
  ⟨h1, h2⟩

theorem ne_of_not_beq {a b : String} (h : ¬ (a == b) = true) : a ≠ b := fun e => h (by simp [e])

theorem no_main_of_len {l : List FailingCheck} {b : Bool} (h : ¬ l.length > 0) : ¬ (l ≠ [] ∧ b = true) :=
  fun hc => h (List.length_pos_iff.mpr hc.1)

theorem no_main_of_not {l : List FailingCheck} {b : Bool} (h : ¬ b = true) : ¬ (l ≠ [] ∧ b = true) :=
  fun hc => h hc.2

theorem no_main_of_not_emit {st : Stepping} {f : Effect} {t : Task} {row : Row} {l : List FailingCheck}
    (h : ¬ (failedOnMain (emit st f).2 t row).2 = true) : ¬ (l ≠ [] ∧ (failedOnMain st t row).2 = true) :=
  fun hc => h hc.2

/-- The testing decision moves its task only where it reads what `MovesAt` says; one that moves nothing writes effects
of the decision's kinds, told marks and pending bounds alone. -/
theorem decideTesting_flag (st : Stepping) (ti : Nat) (cause : String) :
    ((decideTesting st ti cause).1 = true → MovesAt st ti) ∧
      ((decideTesting st ti cause).1 = false → QReach st (decideTesting st ti cause).2) := by
  unfold decideTesting
  simp only [Id.run_bind, Id.run_pure, ↓TestingFrame.pairMatchT]
  repeat' (apply pair_ite (P := fun p => (p.1 = true → MovesAt st ti) ∧ (p.1 = false → QReach st p.2)) <;>
    intro)
  all_goals apply leaf
  all_goals intro hb
  all_goals first
    | exact absurd hb (by decide)
    | (repeat' first
         | with_reducible apply qr_testingWaits
         | with_reducible apply qr_askTestingBound
         | with_reducible apply qr_tellTestingBoundOnce
         | with_reducible apply qr_tellTestingOnMain
         | with_reducible apply QReach.emit
         | exact Or.inl rfl
         | exact Or.inr (Or.inl rfl)
         | exact Or.inr (Or.inr rfl)
       with_reducible exact QReach.refl)
    | (refine ⟨⟨TestingFrame.of_not_not_bool ‹_›, TestingFrame.eq_of_not_bne ‹_›⟩, ne_of_not_beq ‹_›,
         TestingFrame.eq_of_not_bne ‹_›, ?_⟩
       first
         | exact no_main_of_len ‹_›
         | exact no_main_of_not ‹_›
         | exact no_main_of_not_emit ‹_›)

theorem waitMatches_other {st : Stepping} {ti : Nat} {e : TestingEvent}
    (h : ¬ (e.cause == CauseHeadUnread || e.cause == CauseWaitBound) = true) : WaitMatches st ti e := by
  intro hc
  exact absurd (by rcases hc with hc | hc <;> simp [hc]) h

theorem waitMatches_same {st : Stepping} {ti : Nat} {e : TestingEvent}
    (h : ¬ (e.wait.task != (st.s.tasks.getD ti default).id ||
      e.wait.completed != (standingTester st.s (st.s.tasks.getD ti default)).1.completed ||
      e.wait.record != (standingTester st.s (st.s.tasks.getD ti default)).1.record ||
      e.wait.serial != (standingTester st.s (st.s.tasks.getD ti default)).1.serial) = true) :
    WaitMatches st ti e := by
  intro _
  simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, not_or, Decidable.not_not] at h
  exact ⟨h.1.1.1, h.1.1.2, h.1.2, h.2⟩

theorem decided_leaf {st : Stepping} {ti : Nat} {e : TestingEvent} (hm : WaitMatches st ti e) :
    ((decideTesting st ti e.cause).1 = true → MovesAt st ti ∧ WaitMatches st ti e) ∧
      ((decideTesting st ti e.cause).1 = false → QReach st (decideTesting st ti e.cause).2) :=
  ⟨fun h => ⟨(decideTesting_flag st ti e.cause).1 h, hm⟩, (decideTesting_flag st ti e.cause).2⟩

theorem leaf' {st X : Stepping} {ti : Nat} {e : TestingEvent} {b : Bool}
    (h1 : b = true → MovesAt st ti ∧ WaitMatches st ti e) (h2 : b = false → QReach st X) :
    ((pure (b, X) : Id (Bool × Stepping)).run.1 = true → MovesAt st ti ∧ WaitMatches st ti e) ∧
      ((pure (b, X) : Id (Bool × Stepping)).run.1 = false → QReach st (pure (b, X) : Id (Bool × Stepping)).run.2) :=
  ⟨h1, h2⟩

/-- One task's step of the `testing` event moves it only where its decision moves it and the event's wait is its
report's; a step that moves nothing writes effects of the decision's kinds, told marks and pending bounds alone. -/
theorem testingEventStep_flag (st : Stepping) (ti : Nat) (e : TestingEvent) :
    ((testingEventStep st ti e).1 = true → MovesAt st ti ∧ WaitMatches st ti e) ∧
      ((testingEventStep st ti e).1 = false → QReach st (testingEventStep st ti e).2) := by
  unfold testingEventStep
  simp only [Id.run_bind, Id.run_pure, ↓TestingFrame.pairMatchT]
  repeat' (with_reducible apply pair_ite (P := fun p => (p.1 = true → MovesAt st ti ∧ WaitMatches st ti e) ∧
    (p.1 = false → QReach st p.2)) <;> intro)
  all_goals first
    | exact decided_leaf (waitMatches_same ‹_›)
    | exact decided_leaf (waitMatches_other ‹_›)
    | (apply leaf'
       · intro hb; exact absurd hb (by decide)
       · intro _
         repeat' (with_reducible apply qr_tellTestingBoundOnce)
         with_reducible exact QReach.refl)

/-- A loop over `[k, k + n)` whose every pass yields, keeping an invariant indexed by the pass, keeps it. -/
theorem forIn_range'_inv {β : Type} (P : Nat → β → Prop) (f : Nat → β → Id (ForInStep β)) :
    ∀ (n k : Nat) (b : β), P k b →
      (∀ i b, k ≤ i → i < k + n → P i b → ∃ b', f i b = pure (ForInStep.yield b') ∧ P (i + 1) b') →
      P (k + n) (Id.run (forIn (List.range' k n) b f))
  | 0, k, b, h0, _ => h0
  | n + 1, k, b, h0, hs => by
    rw [List.range'_succ, List.forIn_cons]
    obtain ⟨b', hb, hP⟩ := hs k b (Nat.le_refl k) (by omega) h0
    rw [hb]
    have := forIn_range'_inv P f n (k + 1) b' hP fun i x h1 h2 hx => hs i x (by omega) (by omega) hx
    rw [show k + (n + 1) = k + 1 + n by omega]
    exact this

theorem forIn_range0_inv {β : Type} (P : Nat → β → Prop) (f : Nat → β → Id (ForInStep β)) (n : Nat) (b : β)
    (h0 : P 0 b) (hs : ∀ i b, i < n → P i b → ∃ b', f i b = pure (ForInStep.yield b') ∧ P (i + 1) b') :
    P n (Id.run (forIn (List.range' 0 n) b f)) := by
  simpa using forIn_range'_inv P f n 0 b h0 fun i x _ hi hx => hs i x (by omega) hx

theorem decisions_fin (I : Nat → Stepping → Bool → Prop) (R : Stepping → Prop) (n : Nat) (b0 : Stepping × Bool)
    (f : Nat → Stepping × Bool → Id (ForInStep (Stepping × Bool)))
    (hP : I n (Id.run (forIn (List.range' 0 n) b0 f)).1 (Id.run (forIn (List.range' 0 n) b0 f)).2)
    (hfin : ∀ st m, I n st m → R (if m = true then settleAttestations st else st)) :
    R (Id.run (if (Id.run (forIn (List.range' 0 n) b0 f)).2 = true then
      pure (settleAttestations (Id.run (forIn (List.range' 0 n) b0 f)).1)
      else pure (Id.run (forIn (List.range' 0 n) b0 f)).1 : Id Stepping)) := by
  have h := hfin _ _ hP
  split
  · rename_i hm
    rw [if_pos hm] at h
    exact h
  · rename_i hm
    rw [if_neg hm] at h
    exact h

/-- The decisions of the `testing` event, read pass by pass: an invariant of the pass's index, its stepping and
whether a decision moved a task so far, kept by each task's step, gives a property of the settle the event makes where
a decision moved a task, and of the stepping where none did. -/
theorem testingDecisions_inv (s : State) («at» : Core.Time) (e : TestingEvent) (I : Nat → Stepping → Bool → Prop)
    (R : Stepping → Prop) (h0 : I 0 { s, effects := [], «at» } false)
    (hstep : ∀ i st m, i < s.tasks.length → I i st m →
      I (i + 1) (testingEventStep st i e).2 (m || (testingEventStep st i e).1))
    (hfin : ∀ st m, I s.tasks.length st m → R (if m = true then settleAttestations st else st)) :
    R (testingDecisions s «at» e) := by
  unfold testingDecisions
  simp only [Id.run_bind, Std.Legacy.Range.forIn_eq_forIn_range']
  have hsz : [:s.tasks.length].size = s.tasks.length := by simp [Std.Legacy.Range.size]
  rw [hsz]
  refine decisions_fin I R _ _ _ ?_ hfin
  apply forIn_range0_inv (fun i (b : Stepping × Bool) => I i b.1 b.2)
  · exact h0
  · intro i b hi hb
    refine ⟨((testingEventStep b.1 i e).2, b.2 || (testingEventStep b.1 i e).1), ?_, hstep i b.1 b.2 hi hb⟩
    cases h : (testingEventStep b.1 i e).1 <;> simp [h]

/-! #### The rows of a task another task's move leaves -/

/-- `b` holds the rows of task `id` that `a` holds. -/
def RowsOf (id : String) (a b : Stepping) : Prop := ∀ p r, rowOf b.s.rows id p r = rowOf a.s.rows id p r

theorem RowsOf.refl (id : String) (a : Stepping) : RowsOf id a a := fun _ _ => rfl

theorem RowsOf.trans {id : String} {a b c : Stepping} (h1 : RowsOf id a b) (h2 : RowsOf id b c) : RowsOf id a c :=
  fun p r => (h2 p r).trans (h1 p r)

theorem RowsOf.of_eq {id : String} {a b : Stepping} (h : b.s.rows = a.s.rows) : RowsOf id a b :=
  fun p r => by rw [h]

theorem rowOf_filter (id : String) (p : Int64) (r : String) : ∀ rows : List Row,
    rowOf rows id p r = rowOf (rows.filter (·.task == id)) id p r
  | [] => rfl
  | x :: rows => by
    rw [rowOf_cons, List.filter_cons]
    by_cases hx : x.task = id
    · simp only [hx, beq_self_eq_true, ↓reduceIte, rowOf_cons, Bool.true_and]
      split
      · rfl
      · exact rowOf_filter id p r rows
    · have : (x.task == id) = false := by simpa using hx
      simp only [this, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
      exact rowOf_filter id p r rows

theorem filter_set_of_false {α : Type} (p : α → Bool) {v : α} (hv : p v = false) :
    ∀ (l : List α) (i : Nat), (∀ h : i < l.length, p l[i] = false) → (l.set i v).filter p = l.filter p
  | [], _, _ => rfl
  | a :: l, 0, h => by
    have ha : p a = false := h (by simp)
    simp [ha, hv]
  | a :: l, i + 1, h => by
    simp only [List.set_cons_succ, List.filter_cons]
    rw [filter_set_of_false p hv l i fun hi => h (by simp; omega)]

theorem filter_putRow_ne {rows : List Row} {row : Row} {id : String} (h : row.task ≠ id) :
    (putRow rows row).filter (·.task == id) = rows.filter (·.task == id) := by
  have hrow : (row.task == id) = false := by simpa using h
  unfold putRow put
  have hf := @binarySearchFunc_found _ _ _ rows row
    (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role))
  generalize binarySearchFunc rows row
    (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role)) = q at hf
  obtain ⟨i, found⟩ := q
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte, List.filter_append, List.filter_cons, hrow]
    rw [← List.filter_append, List.take_append_drop]
  · obtain ⟨hi, hc⟩ := hf rfl
    simp only [↓reduceIte]
    refine filter_set_of_false (fun x : Row => x.task == id) hrow rows i fun hi' => ?_
    have hk := (rowOrder_eq hc).1
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi', Option.getD_some] at hk
    simpa [hk] using hrow

/-- A row put of another task leaves the row of `id` that `rowOf` finds: `putRow` writes its own key alone. -/
theorem rowOf_putRow_ne {rows : List Row} {row : Row} {id : String} (h : row.task ≠ id) (p : Int64) (r : String) :
    rowOf (putRow rows row) id p r = rowOf rows id p r := by
  rw [rowOf_filter, filter_putRow_ne h, ← rowOf_filter]

theorem RowsOf.put {id : String} {a b : Stepping} {row : Row} (h : b.s.rows = putRow a.s.rows row)
    (hne : row.task ≠ id) : RowsOf id a b :=
  fun p r => by rw [h, rowOf_putRow_ne hne]

theorem enteredRow_task (s : State) (t : Task) (step : LineStep) : (enteredRow s t step).1.task = t.id := by
  have hk := @rowOf_key s.rows t.id t.«at» step.role
  unfold enteredRow
  generalize rowOf s.rows t.id t.«at» step.role = p at hk
  obtain ⟨found, kept⟩ := p
  dsimp only at hk ⊢
  have hbind : ∀ (x : Id ReviewRead) (f : ReviewRead → Id (Row × Bool)), (x >>= f) = f x := fun _ _ => rfl
  cases kept
  all_goals
    simp only [Bool.false_eq_true, ↓reduceIte, hbind]
    repeat' split
    all_goals first | rfl | exact (hk rfl).1

theorem rows_forget (st : Stepping) (task : String) : (forgetRunningAgent st task).s.rows = st.s.rows := by
  obtain ⟨ra, h⟩ := forgetRunningAgent_eq st task
  rw [h]

theorem rows_tellEnded (st : Stepping) (n : Notice) : (tellEnded st n).s.rows = st.s.rows := by
  unfold tellEnded
  split <;> rfl

theorem rows_mootOwed (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed st m by_).s.rows = st.s.rows := by
  rw [mootOwed_eq]

theorem rows_mootAgentTask (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask st task by_).s.rows = st.s.rows := by
  obtain ⟨ws, L, m, h⟩ := mootAgentTask_eq st task by_
  rw [h]

theorem rows_remember (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent st t step claim).s.rows = st.s.rows := by
  obtain ⟨ra, h⟩ := rememberRunningAgent_eq st t step claim
  rw [h]

theorem rows_rememberHeld (st : Stepping) (task : String) : (rememberHeldRetroAgent st task).s.rows = st.s.rows := by
  obtain ⟨ra, h⟩ := rememberHeldRetroAgent_eq st task
  rw [h]

theorem rows_leftFrom (st : Stepping) (t : Task) (d : Int64) : (leftFrom st t d).s.rows = st.s.rows := by
  unfold leftFrom
  split
  · exact rows_mootOwed _ _ _
  · rfl

theorem rows_owe (st : Stepping) (k : EffectKind) (o : Owe) : (owe st k o).s.rows = st.s.rows := rfl

theorem rows_waitAgent (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    (waitAgent st t step start since).s.rows = st.s.rows := by
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure]
  exact rows_mootAgentTask _ _ _

theorem rows_takeMerge (st : Stepping) (t : Task) (step : LineStep) (claim : String) (n : Notice) :
    (takeMerge st t step claim n).s.rows = st.s.rows := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure]
  show (emit _ _).2.s.rows = _
  exact rows_tellEnded _ _

theorem rows_holdsStart (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) :
    (holdsStart st t mb c n).2.s.rows = st.s.rows := by
  unfold holdsStart holdRetro awaitChildren
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first
    | rfl
    | (simp only [emit]; exact rows_tellEnded _ _)
    | exact rows_tellEnded _ _

theorem rows_tellInputHead (st : Stepping) (input source verdict head : String) :
    (tellInputHead st input source verdict head).s.rows = st.s.rows := by
  unfold tellInputHead
  simp only [Id.run_pure, Id.run_bind]
  refine forIn_invariant _ st _ (fun x => x.s.rows = st.s.rows) rfl ?_
  rintro id p h
  repeat' split
  all_goals first
    | exact h
    | simp only [ForInStep.run, emit]; exact h

theorem rows_queue (st : Stepping) (s : State) (T : Task) : (queueAttestationRead st s T).s.rows = st.s.rows := by
  unfold queueAttestationRead
  dsimp only
  repeat' split
  all_goals first | rfl | simp only [emit]

theorem rows_finishPass (st : Stepping) : (finishPass st).s.rows = st.s.rows := by
  unfold finishPass
  refine (SettleFrame.forIn_pos (P := fun n (p : Stepping × Nat) => p.2 = n ∧ p.1.s.rows = st.s.rows)
    _ _ _ ?_ ?_).2
  · refine ⟨rfl, ?_⟩
    refine forIn_invariant _ st _ (fun x : Stepping => x.s.rows = st.s.rows) rfl ?_
    intro _ x hx
    dsimp only
    split
    · exact hx
    · refine forIn_invariant _ x _ (fun y : Stepping => y.s.rows = st.s.rows) hx ?_
      intro _ y hy
      split
      · exact (rows_tellInputHead _ _ _ _ _).trans hy
      · exact hy
  · rintro n hn ⟨x, i⟩ ⟨hi, hx⟩
    dsimp only at hi hx ⊢
    subst hi
    split
    · exact ⟨_, rfl, rfl, hx⟩
    · split
      · exact ⟨_, rfl, rfl, (rows_queue _ _ _).trans hx⟩
      · exact ⟨_, rfl, rfl, (rows_queue _ _ _).trans hx⟩

theorem rows_finishRounds : ∀ (fuel : Nat) (st : Stepping), (finishRounds fuel st).s.rows = st.s.rows
  | 0, _ => rfl
  | fuel + 1, st => by
    unfold finishRounds
    dsimp only
    split
    · exact rows_finishPass st
    · exact (rows_finishRounds fuel _).trans (rows_finishPass st)

theorem rows_finishAttested (st : Stepping) : (finishAttested st).s.rows = st.s.rows := by
  unfold finishAttested
  exact rows_finishRounds _ st

theorem rows_mergeAttested (st : Stepping) (ti : Nat) : (mergeAttested st ti).2.s.rows = st.s.rows := by
  have hq : ∀ (F : Stepping) (t : Task),
      (if onMain t = true then F else queueAttestationRead F F.s t).s.rows = F.s.rows := by
    intro F t
    split
    · rfl
    · exact rows_queue _ _ _
  unfold mergeAttested
  simp only [Id.run_bind]
  split
  · rename_i r heq
    revert heq
    refine SettleFrame.forIn_inv' (fun x : Option (Bool × Stepping) × Unit =>
      x.1 = some r → r.2.s.rows = st.s.rows) _ ?_ _ _ ?_
    · intro _ x _
      split
      · refine ⟨_, Or.inr rfl, fun h => ?_⟩
        cases h
        exact (hq _ _).trans (rows_finishAttested st)
      · exact ⟨_, Or.inl rfl, fun h => by cases h⟩
    · intro h
      cases h
  · exact (hq _ _).trans (rows_finishAttested st)

theorem rows_waitAttestation (st : Stepping) (j : Nat) : (waitAttestation st j).s.rows = st.s.rows := by
  unfold waitAttestation
  dsimp only
  split
  · exact (rows_forget _ _).trans (rows_mootOwed _ _ _)
  · rfl

theorem rows_passAttested (st : Stepping) (j : Nat) : (passAttested st j).2.s.rows = st.s.rows := by
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq, SettleFrame.passGate_eq]
  have hR := rows_mergeAttested
    { st with s.tasks := putTask st.s.tasks j (SettleFrame.passRecorded st j).1 } j
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks j (SettleFrame.passRecorded st j).1 } j = R at hR ⊢
  split
  · split
    · exact (rows_waitAttestation _ _).trans hR
    · split
      · exact hR
      · exact hR
  · split <;> rfl

theorem ite_s_rows {c : Prop} [Decidable c] (a b : Stepping) :
    (if c then a else b).s.rows = if c then a.s.rows else b.s.rows := by
  split <;> rfl

theorem ite_id_s_rows {c : Prop} [Decidable c] (a b : Id Stepping) :
    (Stepping.s (@ite (Id Stepping) c _ a b)).rows = if c then (Stepping.s a).rows else (Stepping.s b).rows := by
  split <;> rfl

theorem rowOf_ite {c : Prop} [Decidable c] (a b : List Row) (x : String) (p : Int64) (r : String) :
    rowOf (if c then a else b) x p r = if c then rowOf a x p r else rowOf b x p r := by
  split <;> rfl

theorem rowsOf_enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (fromAgent : Bool) (failed : FailedInput) {x : String} (hx : t.id ≠ x) :
    RowsOf x st (enterReady st t step claim mb c reason n fromAgent failed) := by
  intro p r
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, Rows.id_pure, Rows.id_run, Rows.id_bind, ite_s_rows, ite_id_s_rows, ite_self,
    rows_tellEnded, rows_mootOwed, rows_takeMerge, rows_remember, rows_mootAgentTask, rows_owe, emit, rowOf_ite]
  repeat' split
  all_goals first
    | rfl
    | exact rowOf_putRow_ne (by rw [enteredRow_task]; exact hx) p r
    | (rename_i hc
       refine rowOf_putRow_ne ?_ p r
       simp only [Bool.and_eq_true] at hc
       show (rowOf st.s.rows t.id t.«at» step.role).1.task ≠ x
       rw [(rowOf_key hc.1.1).1]
       exact hx)

theorem RowsOf.ite_run {x : String} {st : Stepping} {c : Prop} [Decidable c] {a b : Id Stepping}
    (ha : c → RowsOf x st a.run) (hb : ¬ c → RowsOf x st b.run) : RowsOf x st (if c then a else b).run := by
  split
  · exact ha ‹_›
  · exact hb ‹_›

/-- An entry of a task found by its id writes the rows of that task alone. -/
theorem rowsOf_enter (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice)
    (hf : (taskIndex st.s.tasks t.id).2 = true) {x : String} (hx : t.id ≠ x) :
    RowsOf x st (enter st t mb c reason n) := by
  have hF := SettleFrame.frame_holdsStart (forgetRunningAgent st t.id) t mb c n
    (by rw [Rows.forgetRunningAgent_tasks]; exact hf)
  have hR := rows_holdsStart (forgetRunningAgent st t.id) t mb c n
  unfold enter
  simp only [Id.run_bind, Id.run_pure]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c n = q at hF hR ⊢
  obtain ⟨b, st2⟩ := q
  dsimp only at hF hR ⊢
  have hids : st2.s.tasks.map (·.id) = st.s.tasks.map (·.id) := by
    rw [hF.1.2.2.1, Rows.forgetRunningAgent_tasks]
  have hf2 : (taskIndex st2.s.tasks t.id).2 = true := by rw [C5Frames.taskIndex_ids hids]; exact hf
  have hid2 : (st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default).id = t.id := SettleFrame.taskIndex_found hf2
  have hR2 : st2.s.rows = st.s.rows := hR.trans (rows_forget _ _)
  generalize st2.s.tasks.getD (taskIndex st2.s.tasks t.id).1 default = t' at hid2 ⊢
  cases b
  · simp only [Bool.false_eq_true, ↓reduceIte]
    refine RowsOf.ite_run (fun _ => ?_) (fun _ => RowsOf.ite_run (fun _ => RowsOf.ite_run (fun _ => ?_) (fun _ => ?_))
      (fun _ => ?_))
    · exact RowsOf.of_eq ((rows_tellEnded _ _).trans hR2)
    · refine (RowsOf.of_eq hR2).trans (RowsOf.put (row := (enteredRow st2.s t' (stepAt t' t'.«at»).1).1) ?_ ?_)
      · simp only [Id.run_pure, rows_tellEnded, rows_waitAgent, rows_mootOwed]
      · rw [enteredRow_task, hid2]; exact hx
    · exact RowsOf.of_eq ((rows_tellEnded _ _).trans ((rows_waitAgent _ _ _ _ _).trans
        ((rows_mootOwed _ _ _).trans hR2)))
    · simp only [Id.run_pure]
      exact (RowsOf.of_eq hR2).trans (rowsOf_enterReady st2 t' _ _ _ _ _ _ _ _ (by rw [hid2]; exact hx))
  · simp only [↓reduceIte]
    exact RowsOf.of_eq ((rows_rememberHeld _ _).trans hR2)

/-- A task written at index `j` of a list of distinct ids, keeping that index's id, is found there by its id. -/
theorem found_set {l : List Task} {j : Nat} {u : Task} (hj : j < l.length) (hN : (l.map (·.id)).Nodup)
    (hu : u.id = (l.getD j default).id) : taskIndex (l.set j u) u.id = (j, true) := by
  have hN' : ((l.set j u).map (·.id)).Nodup := by rw [C5Frames.map_id_set hu.symm]; exact hN
  have h := SettleFrame.taskIndex_nodup hN' (n := j) (by simpa using hj)
  rwa [SettleFrame.getD_set_self hj] at h

/-- A move on of task `j` keeps every other task's rows. -/
theorem rowsOf_moveOn (st : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup) {id : String}
    (hid : (st.s.tasks.getD j default).id ≠ id) : RowsOf id st (moveOn st j c n w) := by
  obtain ⟨hF, -⟩ := SettleFrame.passAttested_frame st j
  have hR := rows_passAttested st j
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  generalize passAttested st j = p at hF hR ⊢
  obtain ⟨held, st1⟩ := p
  dsimp only at hF hR
  cases held
  · simp only [Bool.false_eq_true, ↓reduceIte]
    have hl1 : j < st1.s.tasks.length := by rw [hF.1.length]; exact hj
    have hN1 : (st1.s.tasks.map (·.id)).Nodup := by rw [hF.1.2.2.1]; exact hN
    have hid1 : (st1.s.tasks.getD j default).id = (st.s.tasks.getD j default).id := SettleFrame.getD_id hF.1.2.2.1 j
    generalize hT : st1.s.tasks.getD j default = T at hid1
    have hMt := (SettleFrame.same_mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted).1
    have hMr := rows_mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted
    generalize mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted = st2 at hMt hMr ⊢
    have hR2 : st2.s.rows = st.s.rows := hMr.trans hR
    have hl2 : j < st2.s.tasks.length := by rw [hMt]; exact hl1
    have hN2 : (st2.s.tasks.map (·.id)).Nodup := by rw [hMt]; exact hN1
    have hT2 : st2.s.tasks.getD j default = T := by rw [hMt, hT]
    split
    · refine RowsOf.of_eq ?_
      simp only [emit, rows_tellEnded, rows_forget]
      exact hR2
    · have hf : (taskIndex (st2.s.tasks.set j { T with «at» := T.«at» + 1 }) T.id).2 = true := by
        rw [found_set (u := { T with «at» := T.«at» + 1 }) hl2 hN2 (by rw [hT2])]
      refine (RowsOf.of_eq hR2).trans ?_
      intro p r
      exact rowsOf_enter { st2 with s.tasks := st2.s.tasks.set j { T with «at» := T.«at» + 1 } }
        { T with «at» := T.«at» + 1 } false c "" n hf (by show T.id ≠ id; rw [hid1]; exact hid) p r
  · simp only [↓reduceIte]
    split
    · exact RowsOf.of_eq hR
    · exact RowsOf.of_eq hR

/-- A move on of task `j` leaves every other task as it was or made done. -/
theorem frame_moveOn (st : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hj : j < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup) :
    SettleFrame.Frame j st (moveOn st j c n w) := by
  obtain ⟨hF, -⟩ := SettleFrame.passAttested_frame st j
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  generalize passAttested st j = p at hF ⊢
  obtain ⟨held, st1⟩ := p
  dsimp only at hF
  cases held
  · simp only [Bool.false_eq_true, ↓reduceIte]
    have hl1 : j < st1.s.tasks.length := by rw [hF.1.length]; exact hj
    have hN1 : (st1.s.tasks.map (·.id)).Nodup := by rw [hF.1.2.2.1]; exact hN
    generalize hT : st1.s.tasks.getD j default = T
    have hS := SettleFrame.same_mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted
    generalize mootOwed st1 (fun o => o.task == T.id && o.place == T.«at») Core.NoLongerWanted = st2 at hS ⊢
    have hF2 : SettleFrame.Frame j st st2 := hF.same hS
    have hl2 : j < st2.s.tasks.length := by rw [hS.1]; exact hl1
    have hN2 : (st2.s.tasks.map (·.id)).Nodup := by rw [hS.1]; exact hN1
    have hT2 : st2.s.tasks.getD j default = T := by rw [hS.1, hT]
    split
    · have h1 : SettleFrame.Frame j st (forgetRunningAgent st2 T.id) :=
        hF2.same (SettleFrame.same_forgetRunningAgent _ _)
      have h2 := SettleFrame.frame_set (forgetRunningAgent st2 T.id) j { T with state := doneState st2.s T }
        (by rw [Rows.forgetRunningAgent_tasks, hT2])
      exact ((h1.trans h2).same (SettleFrame.same_tellEnded _ _)).same (SettleFrame.same_emit _ _)
    · have hf : taskIndex (putTask st2.s.tasks j { T with «at» := T.«at» + 1 }) T.id = (j, true) :=
        found_set (u := { T with «at» := T.«at» + 1 }) hl2 hN2 (by rw [hT2])
      have hN3 : ((putTask st2.s.tasks j { T with «at» := T.«at» + 1 }).map (·.id)).Nodup := by
        unfold putTask
        rw [C5Frames.map_id_set (by rw [hT2])]; exact hN2
      have hE := SettleFrame.frame_enter { st2 with s.tasks := putTask st2.s.tasks j { T with «at» := T.«at» + 1 } }
        { T with «at» := T.«at» + 1 } false c "" n (by show (taskIndex _ T.id).2 = true; rw [hf]) hN3
      have hE' : SettleFrame.Frame j { st2 with s.tasks := putTask st2.s.tasks j { T with «at» := T.«at» + 1 } }
          (enter { st2 with s.tasks := putTask st2.s.tasks j { T with «at» := T.«at» + 1 } }
            { T with «at» := T.«at» + 1 } false c "" n) := by
        have h3 : (taskIndex ({ st2 with s.tasks := putTask st2.s.tasks j { T with «at» := T.«at» + 1 } } :
            Stepping).s.tasks ({ T with «at» := T.«at» + 1 } : Task).id).1 = j := by
          show (taskIndex (putTask st2.s.tasks j { T with «at» := T.«at» + 1 }) T.id).1 = j
          rw [hf]
        rw [h3] at hE
        exact hE
      have h2 := SettleFrame.frame_set st2 j { T with «at» := T.«at» + 1 } (by rw [hT2])
      exact ((hF2.trans h2).trans hE').same (SettleFrame.same_emit _ _)
  · simp only [↓reduceIte]
    split
    · exact hF.same (SettleFrame.same_emit _ _)
    · exact hF

/-! #### What another task's move leaves of the task at an index -/

/-- The task at index `j` of `b` is the one of `a`, with its rows; or one that does not run or waits; or one an input
return sent to its last implementation, where `A` (what the return needed) holds. The ids and the task's line are
`a`'s. -/
def Kept (A : Prop) (a b : Stepping) (j : Nat) : Prop :=
  b.s.tasks.map (·.id) = a.s.tasks.map (·.id) ∧
    (b.s.tasks.getD j default).line = (a.s.tasks.getD j default).line ∧
    ((b.s.tasks.getD j default = a.s.tasks.getD j default ∧ RowsOf (a.s.tasks.getD j default).id a b) ∨
      ((b.s.tasks.getD j default).state ≠ TaskRunning ∨ (b.s.tasks.getD j default).wait ≠ "") ∨
      A ∧ (b.s.tasks.getD j default).«at» = lastImplementation (b.s.tasks.getD j default))

theorem Kept.refl (A : Prop) (a : Stepping) (j : Nat) : Kept A a a j :=
  ⟨rfl, rfl, Or.inl ⟨rfl, RowsOf.refl _ _⟩⟩

theorem Kept.trans {A : Prop} {a b c : Stepping} {j : Nat} (h1 : Kept A a b j) (h2 : Kept A b c j) :
    Kept A a c j := by
  obtain ⟨hi1, hl1, h1⟩ := h1
  obtain ⟨hi2, hl2, h2⟩ := h2
  refine ⟨hi2.trans hi1, hl2.trans hl1, ?_⟩
  rcases h1 with ⟨he1, hr1⟩ | hn1 | hr1
  · rcases h2 with ⟨he2, hr2⟩ | hn2 | hr2
    · refine Or.inl ⟨he2.trans he1, hr1.trans ?_⟩
      rw [← he1]
      exact hr2
    · exact Or.inr (Or.inl hn2)
    · exact Or.inr (Or.inr hr2)
  · rcases h2 with ⟨he2, -⟩ | hn2 | hr2
    · rw [he2]; exact Or.inr (Or.inl hn1)
    · exact Or.inr (Or.inl hn2)
    · exact Or.inr (Or.inr hr2)
  · rcases h2 with ⟨he2, -⟩ | hn2 | hr2
    · rw [he2]; exact Or.inr (Or.inr hr1)
    · exact Or.inr (Or.inl hn2)
    · exact Or.inr (Or.inr hr2)

theorem Kept.mono {A B : Prop} {a b : Stepping} {j : Nat} (hAB : A → B) (h : Kept A a b j) : Kept B a b j := by
  obtain ⟨hi, hl, h⟩ := h
  refine ⟨hi, hl, ?_⟩
  rcases h with h | h | ⟨ha, h⟩
  · exact Or.inl h
  · exact Or.inr (Or.inl h)
  · exact Or.inr (Or.inr ⟨hAB ha, h⟩)

theorem Kept.congr {A : Prop} {a b c : Stepping} {j : Nat} (ht : c.s.tasks = b.s.tasks) (hr : c.s.rows = b.s.rows)
    (h : Kept A a b j) : Kept A a c j := by
  obtain ⟨hi, hl, h⟩ := h
  refine ⟨by rw [ht]; exact hi, by rw [ht]; exact hl, ?_⟩
  rcases h with ⟨he, hr'⟩ | hn | hret
  · exact Or.inl ⟨by rw [ht]; exact he, fun p r => by rw [hr]; exact hr' p r⟩
  · rw [ht]; exact Or.inr (Or.inl hn)
  · rw [ht]; exact Or.inr (Or.inr hret)

theorem Kept.of_same {A : Prop} {a b : Stepping} {j : Nat} (ht : b.s.tasks = a.s.tasks) (hr : b.s.rows = a.s.rows) :
    Kept A a b j :=
  ⟨by rw [ht], by rw [ht], Or.inl ⟨by rw [ht], RowsOf.of_eq hr⟩⟩

theorem Kept.emit {A : Prop} {a b : Stepping} {j : Nat} {f : Effect} (h : Kept A a b j) : Kept A a (emit b f).2 j :=
  Kept.congr rfl rfl h

theorem done_not_running (x : Task) : ({ x with state := TaskDone, wait := "" } : Task).state ≠ TaskRunning := by
  show TaskDone ≠ TaskRunning
  decide

/-- A write of another index's task that leaves every other task as it was or made done, and the rows of the task at
`j`, keeps the task at `j`. -/
theorem Kept.of_frame {A : Prop} {a b : Stepping} {k j : Nat} (hF : SettleFrame.Frame k a b) (hk : j ≠ k)
    (hR : RowsOf (a.s.tasks.getD j default).id a b) : Kept A a b j := by
  refine ⟨hF.1.2.2.1, ?_, ?_⟩
  · rcases hF.2 j hk with h | ⟨-, h⟩ <;> rw [h]
  · rcases hF.2 j hk with h | ⟨-, h⟩
    · exact Or.inl ⟨h, hR⟩
    · rw [h]; exact Or.inr (Or.inl (Or.inl (done_not_running _)))

/-- The task at an index past the list's end is the empty task, which does not run. -/
theorem Kept.past {A : Prop} {a b : Stepping} {j : Nat} (hids : b.s.tasks.map (·.id) = a.s.tasks.map (·.id))
    (hj : ¬ j < a.s.tasks.length) : Kept A a b j := by
  have hb : ¬ j < b.s.tasks.length := by rw [SettleFrame.length_of_ids hids]; exact hj
  have ha' : a.s.tasks.getD j default = default := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hj)]; rfl
  have hb' : b.s.tasks.getD j default = default := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hb)]; rfl
  refine ⟨hids, by rw [ha', hb'], Or.inr (Or.inl (Or.inl ?_))⟩
  rw [hb']
  decide

/-- Two tasks at distinct indices of a list of distinct ids have distinct ids. -/
theorem id_ne {l : List Task} {i j : Nat} (hN : (l.map (·.id)).Nodup) (hi : i < l.length) (hj : j < l.length)
    (hij : i ≠ j) : (l.getD i default).id ≠ (l.getD j default).id := by
  intro he
  have hti := SettleFrame.taskIndex_nodup hN hi
  have htj := SettleFrame.taskIndex_nodup hN hj
  rw [he] at hti
  rw [hti] at htj
  exact hij (Prod.mk.inj htj).1

/-- A move on of the task at `i` keeps every other task. -/
theorem kept_moveOn (A : Prop) (st : Stepping) (i : Nat) (c : Handoff) (n : Notice) (w : StepRecord)
    (hi : i < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup) {j : Nat} (hj : j ≠ i) :
    Kept A st (moveOn st i c n w) j := by
  have hF := frame_moveOn st i c n w hi hN
  by_cases hjl : j < st.s.tasks.length
  · exact Kept.of_frame hF hj (rowsOf_moveOn st i c n w hi hN (id_ne hN hi hjl (Ne.symm hj)))
  · exact Kept.past hF.1.2.2.1 hjl

theorem markAgentWait_tasks_rows (X : Stepping) (n : Nat) (i : String) (why : FailedInput) :
    (markAgentWait X n i why).s.tasks = X.s.tasks ∧ (markAgentWait X n i why).s.rows = X.s.rows := by
  obtain ⟨ws, h⟩ := markAgentWait_eq X n i why
  rw [h]
  exact ⟨rfl, rfl⟩

theorem kept_waitVerifying (A : Prop) (a : Stepping) (k j : Nat) : Kept A a (waitVerifying a k) j := by
  rcases waitVerifying_cases a k with h | ⟨-, h⟩
  · rw [h]; exact Kept.refl _ _ _
  · have hids : (waitVerifying a k).s.tasks.map (·.id) = a.s.tasks.map (·.id) := by
      rw [h]; exact C5Frames.map_id_set rfl
    have hr : (waitVerifying a k).s.rows = a.s.rows := by rw [h]
    refine ⟨hids, ?_, ?_⟩
    · rcases waitVerifying_getD a k j with e | ⟨-, -, -, e⟩ <;> rw [e]
    · rcases waitVerifying_getD a k j with e | ⟨-, -, -, e⟩
      · exact Or.inl ⟨e, RowsOf.of_eq hr⟩
      · rw [e]
        exact Or.inr (Or.inl (Or.inr (by show WaitVerifying ≠ ""; decide)))

theorem kept_tellInputHead (A : Prop) (a : Stepping) (j : Nat) (input source verdict head : String) :
    Kept A a (tellInputHead a input source verdict head) j :=
  Kept.of_same (SettleFrame.same_tellInputHead _ _ _ _ _).1 (rows_tellInputHead _ _ _ _ _)

/-- An input's return writes the returned input alone: it stands at its last implementation, every other task as it
was, with its rows. -/
theorem kept_returnInputStep {A : Prop} (p : Stepping) (t : Task) (row : Row) (c : Handoff) (id : String)
    (hN : (p.s.tasks.map (·.id)).Nodup) (hA : A) (j : Nat) : Kept A p (returnInputStep p t row c id) j := by
  by_cases hc : ((!revocable (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) ||
      lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) == 0) = true
  · rw [returnInputStep_skipped p t row c id hc]
    exact Kept.refl _ _ _
  have hc' := Bool.of_not_eq_true hc
  have hrev : revocable (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) = true := by
    simp only [Bool.or_eq_false_iff, Bool.not_eq_false'] at hc'
    exact hc'.1
  have hk : (taskIndex p.s.tasks id).1 < p.s.tasks.length := by
    refine Classical.byContradiction fun hn => ?_
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_none (Nat.le_of_not_gt hn)] at hrev
    exact absurd hrev (by decide)
  rw [returnInputStep_moved p t row c id hc']
  dsimp only
  generalize hk' : (taskIndex p.s.tasks id).1 = k at hk ⊢
  generalize hI : p.s.tasks.getD k default = I
  have hmv : returnedInput p.s id =
      { I with «at» := lastImplementation I, state := TaskRunning, wait := "", pass := I.pass + 1 } := by
    unfold returnedInput
    rw [hk', hI]
  rw [hmv]
  have hS := SettleFrame.same_leftFrom p I (lastImplementation I)
  have hLr := rows_leftFrom p I (lastImplementation I)
  generalize leftFrom p I (lastImplementation I) = q at hS hLr ⊢
  generalize hM : ({ I with «at» := lastImplementation I, state := TaskRunning, wait := "", pass := I.pass + 1 } :
    Task) = M
  have hMid : M.id = I.id := by rw [← hM]
  have hMline : M.line = I.line := by rw [← hM]
  have hMat : M.«at» = lastImplementation I := by rw [← hM]
  have hql : k < q.s.tasks.length := by rw [hS.1]; exact hk
  have hqN : (q.s.tasks.map (·.id)).Nodup := by rw [hS.1]; exact hN
  have hqk : q.s.tasks.getD k default = I := by rw [hS.1, hI]
  have hf : taskIndex (putTask q.s.tasks k M) M.id = (k, true) := found_set hql hqN (by rw [hqk, hMid])
  have hEF := Rows.enter_frame { q with s.tasks := putTask q.s.tasks k M } M true c "" default
    (by show Rows.key M = Rows.key ((putTask q.s.tasks k M).getD (taskIndex (putTask q.s.tasks k M) M.id).1 default)
        rw [hf]
        unfold putTask
        rw [SettleFrame.getD_set_self hql])
  have hidx : (taskIndex ({ q with s.tasks := putTask q.s.tasks k M } : Stepping).s.tasks M.id).1 = k := by
    show (taskIndex (putTask q.s.tasks k M) M.id).1 = k
    rw [hf]
  rw [hidx] at hEF
  have hER : ∀ x, M.id ≠ x → RowsOf x { q with s.tasks := putTask q.s.tasks k M }
      (enter { q with s.tasks := putTask q.s.tasks k M } M true c "" default) := fun x hx =>
    rowsOf_enter _ _ _ _ _ _ (by show (taskIndex (putTask q.s.tasks k M) M.id).2 = true; rw [hf]) hx
  generalize enter { q with s.tasks := putTask q.s.tasks k M } M true c "" default = P at hEF hER ⊢
  refine Kept.congr (markAgentWait_tasks_rows _ _ _ _).1 (markAgentWait_tasks_rows _ _ _ _).2 ?_
  refine Kept.congr (b := P) rfl rfl ?_
  have hPids : P.s.tasks.map (·.id) = p.s.tasks.map (·.id) := by
    rw [hEF.ids]
    show (q.s.tasks.set k M).map (·.id) = _
    rw [C5Frames.map_id_set (by rw [hqk, hMid]), hS.1]
  by_cases hjl : j < p.s.tasks.length
  · by_cases hjk : j = k
    · subst hjk
      have hkey := hEF.2.2
      have hPk : (P.s.tasks.getD j default).line = M.line ∧ (P.s.tasks.getD j default).«at» = M.«at» := by
        have : (putTask q.s.tasks j M).getD j default = M := by unfold putTask; exact SettleFrame.getD_set_self hql
        rw [this] at hkey
        simp only [Rows.key, Prod.mk.injEq] at hkey
        exact ⟨hkey.2.2.2, hkey.2.1⟩
      refine ⟨hPids, by rw [hPk.1, hMline, hI], Or.inr (Or.inr ⟨hA, ?_⟩)⟩
      show (P.s.tasks.getD j default).«at» = lastImplementation (P.s.tasks.getD j default)
      rw [hPk.2, hMat, lastImplementation_line (hPk.1.trans hMline)]
    · have hPj : P.s.tasks.getD j default = p.s.tasks.getD j default := by
        rw [hEF.2.1 j hjk]
        show (q.s.tasks.set k M).getD j default = _
        rw [SettleFrame.getD_set_ne hjk, hS.1]
      refine ⟨hPids, by rw [hPj], Or.inl ⟨hPj, ?_⟩⟩
      have hne : M.id ≠ (p.s.tasks.getD j default).id := by
        rw [hMid, ← hI]
        exact id_ne hN hk hjl (Ne.symm hjk)
      intro p' r
      exact (hER _ hne p' r).trans (by rw [show ({ q with s.tasks := putTask q.s.tasks k M } : Stepping).s.rows =
        p.s.rows from hLr])
  · exact Kept.past hPids hjl

/-- The entry of a task written at its own index `ti` keeps every other task, with its rows. -/
theorem kept_enter_at {A : Prop} (st q : Stepping) (ti j : Nat) (U : Task) (hS : q.s.tasks = st.s.tasks)
    (hR : q.s.rows = st.s.rows) (hU : U.id = (st.s.tasks.getD ti default).id) (hti : ti < st.s.tasks.length)
    (hN : (st.s.tasks.map (·.id)).Nodup) (hj : j ≠ ti) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    Kept A st (enter { q with s.tasks := putTask q.s.tasks ti U } U mb c reason n) j := by
  have hql : ti < q.s.tasks.length := by rw [hS]; exact hti
  have hqN : (q.s.tasks.map (·.id)).Nodup := by rw [hS]; exact hN
  have hf : taskIndex (putTask q.s.tasks ti U) U.id = (ti, true) := found_set hql hqN (by rw [hS, hU])
  have hEF := Rows.enter_frame { q with s.tasks := putTask q.s.tasks ti U } U mb c reason n
    (by show Rows.key U = Rows.key ((putTask q.s.tasks ti U).getD (taskIndex (putTask q.s.tasks ti U) U.id).1 default)
        rw [hf]
        unfold putTask
        rw [SettleFrame.getD_set_self hql])
  have hidx : (taskIndex ({ q with s.tasks := putTask q.s.tasks ti U } : Stepping).s.tasks U.id).1 = ti := by
    show (taskIndex (putTask q.s.tasks ti U) U.id).1 = ti
    rw [hf]
  rw [hidx] at hEF
  have hids : (enter { q with s.tasks := putTask q.s.tasks ti U } U mb c reason n).s.tasks.map (·.id) =
      st.s.tasks.map (·.id) := by
    rw [hEF.ids]
    show (q.s.tasks.set ti U).map (·.id) = _
    rw [C5Frames.map_id_set (by rw [hS, hU]), hS]
  by_cases hjl : j < st.s.tasks.length
  · have hPj : (enter { q with s.tasks := putTask q.s.tasks ti U } U mb c reason n).s.tasks.getD j default =
        st.s.tasks.getD j default := by
      rw [hEF.2.1 j hj]
      show (q.s.tasks.set ti U).getD j default = _
      rw [SettleFrame.getD_set_ne hj, hS]
    refine ⟨hids, by rw [hPj], Or.inl ⟨hPj, ?_⟩⟩
    have hne : U.id ≠ (st.s.tasks.getD j default).id := by
      rw [hU]
      exact id_ne hN hti hjl (Ne.symm hj)
    intro p r
    exact (rowsOf_enter _ _ _ _ _ _ (by show (taskIndex (putTask q.s.tasks ti U) U.id).2 = true; rw [hf]) hne p r).trans
      (by rw [show ({ q with s.tasks := putTask q.s.tasks ti U } : Stepping).s.rows = st.s.rows from hR])
  · exact Kept.past hids hjl

/-- A return of failed inputs by the task at `ti` keeps every other task, but the inputs it holds for a verifying
(which then wait) and those it sends to their last implementation, where the plan attests. -/
theorem kept_returnAttested (st : Stepping) (ti : Nat) (c : Handoff) (hN : (st.s.tasks.map (·.id)).Nodup)
    {j : Nat} (hj : j ≠ ti) : Kept (st.s.attests = true) st (returnAttested st ti c).2 j := by
  by_cases hg : (!st.s.attests || implements (st.s.tasks.getD ti default) ||
      (attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested
    simp only [Id.run_bind, Id.run_pure, hg, ↓reduceIte]
    exact Kept.refl _ _ _
  by_cases hf : (failedFor st ti).length == 0
  · unfold Workflow.returnAttested
    simp only [Id.run_bind, Id.run_pure, hg, Bool.false_eq_true, ↓reduceIte]
    simp only [failedFor] at hf
    simp only [hf, ↓reduceIte]
    exact Kept.refl _ _ _
  have hg' := Bool.of_not_eq_true hg
  simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] at hg'
  obtain ⟨⟨ha, himp⟩, hins⟩ := hg'
  have hf' : failedFor st ti ≠ [] := by
    intro hn; rw [hn] at hf; exact hf rfl
  have hW : Kept (st.s.attests = true) st (waitAttestation st ti) j := by
    by_cases hjl : j < st.s.tasks.length
    · exact Kept.of_frame (SettleFrame.frame_waitAttestation st ti) hj (RowsOf.of_eq (rows_waitAttestation st ti))
    · exact Kept.past (SettleFrame.frame_waitAttestation st ti).1.2.2.1 hjl
  have h1 : Kept (st.s.attests = true) st
      (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)) j := by
    unfold failedTells
    refine C5Reach.forIn_keep (fun q : Stepping => Kept (st.s.attests = true) st q j) hW fun _ _ b hb => ?_
    show Kept _ st (tellInputHead b _ _ _ _) j
    exact hb.trans (kept_tellInputHead _ _ _ _ _ _ _)
  rcases Bool.eq_false_or_eq_true (aTaskVerifies st.s.tasks) with hv | hv
  · rw [returnAttested_held_trace st ti c ha himp hins hf' hv]
    exact holdInputs_inv (fun q : Stepping => Kept (st.s.attests = true) st q j)
      (fun x k hx => hx.trans (kept_waitVerifying _ _ _ _)) _ _ h1
  · rw [returnAttested_input_trace st ti c ha himp hins hf' hv, returnInputTrace_loop]
    refine C5Reach.forIn_keep (fun q : Stepping => Kept (st.s.attests = true) st q j) h1 fun _ _ b hb => ?_
    show Kept _ st (returnInputStep b _ _ _ _) j
    exact hb.trans (kept_returnInputStep b _ _ _ _ (by rw [hb.1]; exact hN) ha j)

/-- A return of the task at `ti` keeps every other task, but the inputs its failed attestation holds or sends back. -/
theorem kept_returnWork (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (n : Notice)
    (w : StepRecord) (hti : ti < st.s.tasks.length) (hN : (st.s.tasks.map (·.id)).Nodup) {j : Nat} (hj : j ≠ ti) :
    Kept (st.s.attests = true) st (returnWork st ti rt c reason n w) j := by
  have hr := kept_returnAttested (c := c) st ti hN hj
  unfold returnWork
  dsimp only [Id.run, pure, bind]
  generalize hra : returnAttested st ti c = p at hr ⊢
  obtain ⟨returned, P⟩ := p
  dsimp only at hr ⊢
  cases returned
  · have hP : P = st := by
      have := returnAttested_false (c := c) (st := st) (ti := ti) (by rw [hra])
      rw [hra] at this
      exact this
    subst hP
    simp only [Bool.false_eq_true, ↓reduceIte]
    split
    · exact Kept.refl _ _ _
    · generalize hT : P.s.tasks.getD ti default = T
      have hK := kept_enter_at (A := P.s.attests = true) P (leftFrom P T (returnPlace T rt)) ti j
        { T with wait := "", «at» := returnPlace T rt, pass := T.pass + 1 }
        (SettleFrame.same_leftFrom _ _ _).1 (rows_leftFrom _ _ _) (by rw [← hT]) hti hN hj true c reason n
      apply Kept.emit
      exact hK
  · simp only [↓reduceIte]
    split
    · exact Kept.congr rfl rfl hr
    · exact hr

/-- `standingTester` reads the rows of the task it is given alone, and its run only for the run it answers. -/
theorem standingTester_rows {a b : State} {t : Task} (h : ∀ p r, rowOf a.rows t.id p r = rowOf b.rows t.id p r) :
    (standingTester a t).2.2 = (standingTester b t).2.2 ∧ (standingTester a t).1 = (standingTester b t).1 := by
  unfold standingTester
  simp only [Id.run_bind, Id.run_pure, ↓TestingFrame.pairMatchT, h]
  constructor <;> (repeat' split) <;> rfl

end C5Testing

end Workflow
