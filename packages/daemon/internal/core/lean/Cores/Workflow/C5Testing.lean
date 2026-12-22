import Cores.Workflow.C5TestingSteps

/-!
# What the testing decision and the `testing` event write, for C5

The frames `C5.lean` reads at the testing decision of a taken report and at the `testing` event, over the steps of
`C5TestingSteps.lean`: the check states and the CI setting a move leaves (the `cfg_` lemmas), the decision's walk with
what it read before it moved (`MKeeps`), and a taken report's path with its own decision's guard (`TReach`).
-/

namespace Workflow

set_option linter.unusedSimpArgs false

variable {s : State} {e : Event} {A : List Applied}

namespace C5Testing

/-! #### The check states a move of a task leaves

The testing decision reads the check states held (`tested`) and whether the plan leaves CI (`leavesCI`), through
`testingMoveOf`. No write of a move changes them, so a later decision of the same event reads them as the input
holds them. -/

theorem cfg_forget (st : Stepping) (task : String) :
    (forgetRunningAgent st task).s.tested = st.s.tested ∧ (forgetRunningAgent st task).s.leavesCI = st.s.leavesCI := by
  obtain ⟨ra, h⟩ := forgetRunningAgent_eq st task
  rw [h]; exact ⟨rfl, rfl⟩

theorem cfg_tellEnded (st : Stepping) (n : Notice) :
    (tellEnded st n).s.tested = st.s.tested ∧ (tellEnded st n).s.leavesCI = st.s.leavesCI := by
  unfold tellEnded
  split <;> exact ⟨rfl, rfl⟩

theorem cfg_mootOwed (st : Stepping) (m : Owed → Bool) (by_ : Core.Withdrawal) :
    (mootOwed st m by_).s.tested = st.s.tested ∧ (mootOwed st m by_).s.leavesCI = st.s.leavesCI := by
  rw [mootOwed_eq]; exact ⟨rfl, rfl⟩

theorem cfg_mootAgentTask (st : Stepping) (task : String) (by_ : Core.Withdrawal) :
    (mootAgentTask st task by_).s.tested = st.s.tested ∧
      (mootAgentTask st task by_).s.leavesCI = st.s.leavesCI := by
  obtain ⟨ws, L, m, h⟩ := mootAgentTask_eq st task by_
  rw [h]; exact ⟨rfl, rfl⟩

theorem cfg_remember (st : Stepping) (t : Task) (step : LineStep) (claim : String) :
    (rememberRunningAgent st t step claim).s.tested = st.s.tested ∧
      (rememberRunningAgent st t step claim).s.leavesCI = st.s.leavesCI := by
  obtain ⟨ra, h⟩ := rememberRunningAgent_eq st t step claim
  rw [h]; exact ⟨rfl, rfl⟩

theorem cfg_rememberHeld (st : Stepping) (task : String) :
    (rememberHeldRetroAgent st task).s.tested = st.s.tested ∧
      (rememberHeldRetroAgent st task).s.leavesCI = st.s.leavesCI := by
  obtain ⟨ra, h⟩ := rememberHeldRetroAgent_eq st task
  rw [h]; exact ⟨rfl, rfl⟩

theorem cfg_leftFrom (st : Stepping) (t : Task) (d : Int64) :
    (leftFrom st t d).s.tested = st.s.tested ∧ (leftFrom st t d).s.leavesCI = st.s.leavesCI := by
  unfold leftFrom
  split
  · exact cfg_mootOwed _ _ _
  · exact ⟨rfl, rfl⟩

theorem cfg_owe (st : Stepping) (k : EffectKind) (o : Owe) :
    (owe st k o).s.tested = st.s.tested ∧ (owe st k o).s.leavesCI = st.s.leavesCI := ⟨rfl, rfl⟩

theorem cfg_waitAgent (st : Stepping) (t : Task) (step : LineStep) (start : Owe) (since : Core.Time) :
    (waitAgent st t step start since).s.tested = st.s.tested ∧
      (waitAgent st t step start since).s.leavesCI = st.s.leavesCI := by
  unfold waitAgent
  simp only [Id.run_bind, Id.run_pure]
  exact cfg_mootAgentTask _ _ _

theorem cfg_takeMerge (st : Stepping) (t : Task) (step : LineStep) (claim : String) (n : Notice) :
    (takeMerge st t step claim n).s.tested = st.s.tested ∧ (takeMerge st t step claim n).s.leavesCI = st.s.leavesCI := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure]
  show (emit _ _).2.s.tested = _ ∧ (emit _ _).2.s.leavesCI = _
  exact cfg_tellEnded _ _

theorem cfg_holdsStart (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (n : Notice) :
    (holdsStart st t mb c n).2.s.tested = st.s.tested ∧ (holdsStart st t mb c n).2.s.leavesCI = st.s.leavesCI := by
  unfold holdsStart holdRetro awaitChildren
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  all_goals first
    | exact ⟨rfl, rfl⟩
    | (simp only [emit]; exact cfg_tellEnded _ _)
    | exact cfg_tellEnded _ _

theorem cfg_tellInputHead (st : Stepping) (input source verdict head : String) :
    (tellInputHead st input source verdict head).s.tested = st.s.tested ∧
      (tellInputHead st input source verdict head).s.leavesCI = st.s.leavesCI := by
  unfold tellInputHead
  simp only [Id.run_pure, Id.run_bind]
  refine forIn_invariant _ st _ (fun x => x.s.tested = st.s.tested ∧ x.s.leavesCI = st.s.leavesCI) ⟨rfl, rfl⟩ ?_
  rintro id p h
  repeat' split
  all_goals first
    | exact h
    | simp only [ForInStep.run, emit]; exact h

theorem cfg_queue (st : Stepping) (s : State) (T : Task) :
    (queueAttestationRead st s T).s.tested = st.s.tested ∧
      (queueAttestationRead st s T).s.leavesCI = st.s.leavesCI := by
  unfold queueAttestationRead
  dsimp only
  repeat' split
  all_goals first | exact ⟨rfl, rfl⟩ | (simp only [emit]; exact ⟨rfl, rfl⟩)

/-- `b` holds the check states held and the CI setting of `a`. -/
local macro "Cfg " a:term:max b:term:max : term =>
  `((Stepping.s $b).tested = (Stepping.s $a).tested ∧ (Stepping.s $b).leavesCI = (Stepping.s $a).leavesCI)

theorem cfg_comp {a b c : Stepping} (h1 : Cfg a b) (h2 : Cfg b c) : Cfg a c := ⟨h2.1.trans h1.1, h2.2.trans h1.2⟩

theorem cfg_finishPass (st : Stepping) : Cfg st (finishPass st) := by
  unfold finishPass
  refine (SettleFrame.forIn_pos (P := fun n (p : Stepping × Nat) => p.2 = n ∧ Cfg st p.1) _ _ _ ?_ ?_).2
  · refine ⟨rfl, ?_⟩
    refine forIn_invariant _ st _ (fun x : Stepping => Cfg st x) ⟨rfl, rfl⟩ ?_
    intro _ x hx
    dsimp only
    split
    · exact hx
    · refine forIn_invariant _ x _ (fun y : Stepping => Cfg st y) hx ?_
      intro _ y hy
      split
      · exact cfg_comp hy (cfg_tellInputHead _ _ _ _ _)
      · exact hy
  · rintro n hn ⟨x, i⟩ ⟨hi, hx⟩
    dsimp only at hi hx ⊢
    subst hi
    split
    · exact ⟨_, rfl, rfl, hx⟩
    · split
      · exact ⟨_, rfl, rfl, cfg_comp hx (cfg_queue _ _ _)⟩
      · exact ⟨_, rfl, rfl, cfg_comp hx (cfg_queue _ _ _)⟩

theorem cfg_finishRounds : ∀ (fuel : Nat) (st : Stepping), Cfg st (finishRounds fuel st)
  | 0, _ => ⟨rfl, rfl⟩
  | fuel + 1, st => by
    unfold finishRounds
    dsimp only
    split
    · exact cfg_finishPass st
    · exact cfg_comp (cfg_finishPass st) (cfg_finishRounds fuel _)

theorem cfg_finishAttested (st : Stepping) : Cfg st (finishAttested st) := by
  unfold finishAttested
  exact cfg_finishRounds _ st

theorem cfg_mergeAttested (st : Stepping) (ti : Nat) : Cfg st (mergeAttested st ti).2 := by
  have hq : ∀ (F : Stepping) (t : Task), Cfg F (if onMain t = true then F else queueAttestationRead F F.s t) := by
    intro F t
    split
    · exact ⟨rfl, rfl⟩
    · exact cfg_queue _ _ _
  unfold mergeAttested
  simp only [Id.run_bind]
  split
  · rename_i r heq
    revert heq
    refine SettleFrame.forIn_inv' (fun x : Option (Bool × Stepping) × Unit => x.1 = some r → Cfg st r.2) _ ?_ _ _ ?_
    · intro _ x _
      split
      · refine ⟨_, Or.inr rfl, fun h => ?_⟩
        cases h
        exact cfg_comp (cfg_finishAttested st) (hq _ _)
      · exact ⟨_, Or.inl rfl, fun h => by cases h⟩
    · intro h
      cases h
  · exact cfg_comp (cfg_finishAttested st) (hq _ _)

theorem cfg_waitAttestation (st : Stepping) (j : Nat) : Cfg st (waitAttestation st j) := by
  unfold waitAttestation
  dsimp only
  split
  · exact cfg_comp (cfg_mootOwed _ _ _) (cfg_forget _ _)
  · exact ⟨rfl, rfl⟩

theorem cfg_passAttested (st : Stepping) (j : Nat) : Cfg st (passAttested st j).2 := by
  rw [SettleFrame.passAttested_eq, SettleFrame.recordThen_eq, SettleFrame.passGate_eq]
  have hR := cfg_mergeAttested { st with s.tasks := putTask st.s.tasks j (SettleFrame.passRecorded st j).1 } j
  generalize mergeAttested { st with s.tasks := putTask st.s.tasks j (SettleFrame.passRecorded st j).1 } j = R at hR ⊢
  split
  · split
    · exact cfg_comp hR (cfg_waitAttestation _ _)
    · split
      · exact hR
      · exact hR
  · split <;> exact ⟨rfl, rfl⟩

theorem ite_s_cfg {c : Prop} [Decidable c] (a b : Stepping) :
    (if c then a else b).s.tested = (if c then a.s.tested else b.s.tested) ∧
      (if c then a else b).s.leavesCI = (if c then a.s.leavesCI else b.s.leavesCI) := by
  split <;> exact ⟨rfl, rfl⟩

theorem ite_id_s_cfg {c : Prop} [Decidable c] (a b : Id Stepping) :
    (Stepping.s (@ite (Id Stepping) c _ a b)).tested = (if c then (Stepping.s a).tested else (Stepping.s b).tested) ∧
      (Stepping.s (@ite (Id Stepping) c _ a b)).leavesCI =
        (if c then (Stepping.s a).leavesCI else (Stepping.s b).leavesCI) := by
  split <;> exact ⟨rfl, rfl⟩

theorem cfg_enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (n : Notice) (fromAgent : Bool) (failed : FailedInput) :
    Cfg st (enterReady st t step claim mb c reason n fromAgent failed) := by
  unfold enterReady
  simp only [Id.run_bind, Id.run_pure, Rows.id_pure, Rows.id_run, Rows.id_bind, ite_s_cfg, ite_id_s_cfg, ite_self,
    cfg_tellEnded, cfg_mootOwed, cfg_takeMerge, cfg_remember, cfg_mootAgentTask, cfg_owe, emit, and_self]

theorem cfg_enter (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (n : Notice) :
    Cfg st (enter st t mb c reason n) := by
  have hR := cfg_holdsStart (forgetRunningAgent st t.id) t mb c n
  unfold enter
  simp only [Id.run_bind, Id.run_pure]
  generalize holdsStart (forgetRunningAgent st t.id) t mb c n = q at hR ⊢
  obtain ⟨b, st2⟩ := q
  dsimp only at hR ⊢
  have hR2 : Cfg st st2 := cfg_comp (cfg_forget st t.id) hR
  cases b
  · simp only [Bool.false_eq_true, ↓reduceIte]
    repeat' split
    all_goals simp only [Id.run_pure, cfg_tellEnded, cfg_waitAgent, cfg_mootOwed, cfg_enterReady, hR2.1, hR2.2,
      and_self]
  · simp only [↓reduceIte, Id.run_pure, cfg_rememberHeld, hR2.1, hR2.2, and_self]

theorem cfg_moveOn (st : Stepping) (j : Nat) (c : Handoff) (n : Notice) (w : StepRecord) :
    Cfg st (moveOn st j c n w) := by
  have hR := cfg_passAttested st j
  unfold moveOn
  dsimp only [Id.run, pure, bind]
  generalize passAttested st j = p at hR ⊢
  obtain ⟨held, st1⟩ := p
  dsimp only at hR
  cases held
  · simp only [Bool.false_eq_true, ↓reduceIte]
    repeat' split
    all_goals simp only [emit, cfg_tellEnded, cfg_forget, cfg_mootOwed, cfg_enter, hR.1, hR.2, and_self]
  · simp only [↓reduceIte]
    repeat' split
    all_goals simp only [emit, hR.1, hR.2, and_self]

theorem cfg_markAgentWait (X : Stepping) (n : Nat) (i : String) (why : FailedInput) :
    Cfg X (markAgentWait X n i why) := by
  obtain ⟨ws, h⟩ := markAgentWait_eq X n i why
  rw [h]; exact ⟨rfl, rfl⟩

theorem cfg_waitVerifying (a : Stepping) (k : Nat) : Cfg a (waitVerifying a k) := by
  rcases waitVerifying_cases a k with h | ⟨-, h⟩ <;> (rw [h]; exact ⟨rfl, rfl⟩)

theorem cfg_returnInputStep (p : Stepping) (t : Task) (row : Row) (c : Handoff) (id : String) :
    Cfg p (returnInputStep p t row c id) := by
  by_cases hc : ((!revocable (p.s.tasks.getD (taskIndex p.s.tasks id).1 default)) ||
      lastImplementation (p.s.tasks.getD (taskIndex p.s.tasks id).1 default) == 0) = true
  · rw [returnInputStep_skipped p t row c id hc]; exact ⟨rfl, rfl⟩
  rw [returnInputStep_moved p t row c id (Bool.of_not_eq_true hc)]
  dsimp only
  simp only [cfg_markAgentWait, cfg_enter, cfg_leftFrom, and_self]

theorem cfg_returnAttested (st : Stepping) (ti : Nat) (c : Handoff) : Cfg st (returnAttested st ti c).2 := by
  by_cases hg : (!st.s.attests || implements (st.s.tasks.getD ti default) ||
      (attestedInputs st.s (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).length == 0) = true
  · unfold Workflow.returnAttested
    simp only [Id.run_bind, Id.run_pure, hg, ↓reduceIte, and_self]
  by_cases hf : (failedFor st ti).length == 0
  · unfold Workflow.returnAttested
    simp only [Id.run_bind, Id.run_pure, hg, Bool.false_eq_true, ↓reduceIte]
    simp only [failedFor] at hf
    simp only [hf, ↓reduceIte]
    exact ⟨rfl, rfl⟩
  have hg' := Bool.of_not_eq_true hg
  simp only [Bool.or_eq_false_iff, Bool.not_eq_false', beq_eq_false_iff_ne, ne_eq, List.length_eq_zero_iff] at hg'
  obtain ⟨⟨ha, himp⟩, hins⟩ := hg'
  have hf' : failedFor st ti ≠ [] := by
    intro hn; rw [hn] at hf; exact hf rfl
  have h1 : Cfg st (failedTells (waitAttestation st ti) (st.s.tasks.getD ti default) (toldFor st ti)) := by
    unfold failedTells
    refine C5Reach.forIn_keep (fun q : Stepping => Cfg st q) (cfg_waitAttestation st ti) fun _ _ b hb => ?_
    show Cfg st (tellInputHead b _ _ _ _)
    exact cfg_comp hb (cfg_tellInputHead _ _ _ _ _)
  rcases Bool.eq_false_or_eq_true (aTaskVerifies st.s.tasks) with hv | hv
  · rw [returnAttested_held_trace st ti c ha himp hins hf' hv]
    exact holdInputs_inv (fun q : Stepping => Cfg st q) (fun x k hx => cfg_comp hx (cfg_waitVerifying _ _)) _ _ h1
  · rw [returnAttested_input_trace st ti c ha himp hins hf' hv, returnInputTrace_loop]
    refine C5Reach.forIn_keep (fun q : Stepping => Cfg st q) h1 fun _ _ b hb => ?_
    show Cfg st (returnInputStep b _ _ _ _)
    exact cfg_comp hb (cfg_returnInputStep _ _ _ _ _)

theorem cfg_returnWork (st : Stepping) (ti : Nat) (rt : Int64) (c : Handoff) (reason : String) (n : Notice)
    (w : StepRecord) : Cfg st (returnWork st ti rt c reason n w) := by
  have hr := cfg_returnAttested st ti c
  unfold returnWork
  dsimp only [Id.run, pure, bind]
  generalize returnAttested st ti c = p at hr ⊢
  obtain ⟨returned, P⟩ := p
  dsimp only at hr ⊢
  cases returned
  · simp only [Bool.false_eq_true, ↓reduceIte]
    repeat' split
    all_goals simp only [emit, cfg_enter, cfg_leftFrom, hr.1, hr.2, and_self]
  · simp only [↓reduceIte]
    repeat' split
    all_goals simp only [emit, hr.1, hr.2, and_self]

/-- `testingMoveOf` reads the check states held and whether the plan leaves CI, beside the task, row and head. -/
theorem testingMoveOf_cfg {a b : State} (h1 : b.tested = a.tested) (h2 : b.leavesCI = a.leavesCI) (t : Task)
    (row : Row) (head : String) : testingMoveOf b t row head = testingMoveOf a t row head := by
  unfold testingMoveOf
  rw [h1, h2]

/-! #### The testing decision, read with its move -/

/-- What a property of a stepping must keep for the testing decision of the task at `ti` of `st` to keep it, as
`TestingFrame.Keeps` says, where a move is of a task the decision moves (`MovesAt`) and `W` holds, a move on is where
no check fails at the tested head, and a return is where one does, to the place the decision's test record names
(`namedReturn`). -/
structure MKeeps (K : Stepping → Prop) (st : Stepping) (ti : Nat) (W : Prop) : Prop where
  emit : ∀ (q : Stepping) (f : Effect), TestingFrame.DecisionKind f.kind → K q → K (Workflow.emit q f).2
  told : ∀ (q : Stepping) (told : List Told), K q → K { q with s.told := told }
  bounds : ∀ (q : Stepping) (ws : List TestingWait), K q → K { q with s.waitBounds := ws }
  evidence : ∀ (q : Stepping) (row : Row) (entry : Run) (fails : Bool), q.s.tasks = st.s.tasks → K q →
    K (settleTesterEvidence q ti row entry fails)
  movedAt : ∀ (q : Stepping) (m : Core.Time), K q → K { q with s.movedAt := m }
  moveOn : ∀ (q : Stepping) (c : Handoff) (n : Notice) (w : StepRecord), q.s.tasks = st.s.tasks → MovesAt st ti → W →
    (testingMoveOf st.s (st.s.tasks.getD ti default) (standingTester st.s (st.s.tasks.getD ti default)).1
      (standingTester st.s (st.s.tasks.getD ti default)).1.testedHead).failing = [] →
    K q → K (Workflow.moveOn q ti c n w)
  returnWork : ∀ (q : Stepping) (c : Handoff) (reason : String) (n : Notice) (w : StepRecord),
    q.s.tasks = st.s.tasks → MovesAt st ti → W →
    (testingMoveOf st.s (st.s.tasks.getD ti default) (standingTester st.s (st.s.tasks.getD ti default)).1
      (standingTester st.s (st.s.tasks.getD ti default)).1.testedHead).failing ≠ [] →
    K q → K (Workflow.returnWork q ti
      (namedReturn q.s.issue (q.s.tasks.getD ti default) (standingTester st.s (st.s.tasks.getD ti default)).1) c reason
      n w)

theorem nil_of_len_beq {α : Type} {l : List α} (h : (l.length == 0) = true) : l = [] :=
  List.length_eq_zero_iff.mp (by simpa using h)

theorem ne_nil_of_len_beq {α : Type} {l : List α} (h : ¬ (l.length == 0) = true) : l ≠ [] := fun hn =>
  h (by rw [hn]; rfl)

section
variable {K : Stepping → Prop} {st : Stepping} {ti : Nat} {W : Prop} (hk : MKeeps K st ti W)
include hk

theorem MKeeps.tellTestingWait {q : Stepping} (h : K q) (t : Task) (row : Row) (m : TestingMove) :
    K (Workflow.tellTestingWait q t row m) := by
  unfold Workflow.tellTestingWait
  exact hk.emit _ _ (Or.inl rfl) h

theorem MKeeps.askTestingBound {q : Stepping} (h : K q) (w : TestingWait) : K (Workflow.askTestingBound q w) := by
  unfold Workflow.askTestingBound
  exact hk.bounds _ _ (hk.emit _ _ (Or.inr (Or.inr rfl)) h)

theorem MKeeps.tellTestingBoundOnce {q : Stepping} (h : K q) (t : Task) (row : Row) (entry : Run)
    (m : TestingMove) : K (Workflow.tellTestingBoundOnce q t row entry m) := by
  unfold Workflow.tellTestingBoundOnce
  try dsimp only
  split
  · exact h
  · exact hk.tellTestingWait (hk.told _ _ h) _ _ _

theorem MKeeps.testingWaits {q : Stepping} (h : K q) (t : Task) (row : Row) (entry : Run) (cause : String)
    (m : TestingMove) : K (Workflow.testingWaits q t row entry cause m) := by
  unfold Workflow.testingWaits
  repeat' split
  all_goals first
    | exact h
    | exact hk.tellTestingWait h _ _ _
    | exact hk.tellTestingBoundOnce h _ _ _ _

theorem MKeeps.tellTestingOnMain {q : Stepping} (h : K q) (t : Task) (row : Row) (entry : Run) (m : TestingMove)
    (failed : List String) : K (Workflow.tellTestingOnMain q t row entry m failed) := by
  unfold Workflow.tellTestingOnMain
  try dsimp only
  split
  · exact h
  · exact hk.emit _ _ (Or.inl rfl) (hk.told _ _ h)

theorem MKeeps.emit' {q : Stepping} {f : Effect} (h : K q) (hf : TestingFrame.DecisionKind f.kind) :
    K (Workflow.emit q f).2 :=
  hk.emit q f hf h

theorem MKeeps.moved_moveOn (hM : MovesAt st ti) (hW : W) {R : Stepping} (hR : K R) (hRt : R.s.tasks = st.s.tasks)
    (entry : Run) (fails : Bool) (c : Handoff) (n : Notice) (w : StepRecord)
    (hf : (testingMoveOf st.s (st.s.tasks.getD ti default) (standingTester st.s (st.s.tasks.getD ti default)).1
      (standingTester st.s (st.s.tasks.getD ti default)).1.testedHead).failing = []) :
    K (Workflow.moveOn { settleTesterEvidence R ti (standingTester st.s (st.s.tasks.getD ti default)).1 entry fails with
      s.movedAt := (settleTesterEvidence R ti (standingTester st.s (st.s.tasks.getD ti default)).1 entry fails).«at» }
      ti c n w) :=
  hk.moveOn _ c n w ((TestingFrame.settleTesterEvidence_tasks R ti _ entry fails).trans hRt) hM hW hf
    (hk.movedAt _ _ (hk.evidence _ _ entry fails hRt hR))

theorem MKeeps.moved_returnWork (hM : MovesAt st ti) (hW : W) {R : Stepping} (hR : K R)
    (hRt : R.s.tasks = st.s.tasks) (entry : Run) (fails : Bool) (c : Handoff) (reason : String) (n : Notice)
    (w : StepRecord)
    (hf : (testingMoveOf st.s (st.s.tasks.getD ti default) (standingTester st.s (st.s.tasks.getD ti default)).1
      (standingTester st.s (st.s.tasks.getD ti default)).1.testedHead).failing ≠ []) :
    K (Workflow.returnWork { settleTesterEvidence R ti (standingTester st.s (st.s.tasks.getD ti default)).1 entry fails
      with s.movedAt := (settleTesterEvidence R ti (standingTester st.s (st.s.tasks.getD ti default)).1 entry fails).«at» }
      ti (namedReturn (settleTesterEvidence R ti (standingTester st.s (st.s.tasks.getD ti default)).1 entry fails).s.issue
        ((settleTesterEvidence R ti (standingTester st.s (st.s.tasks.getD ti default)).1 entry fails).s.tasks.getD ti
          default) (standingTester st.s (st.s.tasks.getD ti default)).1) c reason n w) :=
  hk.returnWork _ c reason n w ((TestingFrame.settleTesterEvidence_tasks R ti _ entry fails).trans hRt) hM hW hf
    (hk.movedAt _ _ (hk.evidence _ _ entry fails hRt hR))

end

open Lean Elab Tactic Meta in
/-- One write of the testing decision, chosen by the head of the stepping `x` of the goal `K x`, with the local
`hk : MKeeps K st ti W` (`TestingFrame`'s `testing_step`); `exact h` where no write applies. -/
elab "mkeeps_step" : tactic => do
  let tgt ← instantiateMVars (← getMainTarget)
  let x := tgt.appArg!
  let inner : Option Expr := match x with
    | .proj ``Prod 1 e => some e
    | _ => if x.isAppOfArity ``Prod.snd 3 then some x.appArg! else none
  let head := match inner with
    | some e => e.getAppFn.constName?
    | none => x.getAppFn.constName?
  let hk := mkIdent `hk
  let lemma (n : Name) : TacticM (TSyntax `tactic) := `(tactic| apply $(mkIdent n) $hk)
  let plain (n : Name) : TacticM (TSyntax `tactic) := `(tactic| apply $(mkIdent n))
  let tac ← (match inner.isSome, head with
    | true, some ``Id.run => plain `Workflow.TestingFrame.keeps_run_snd
    | true, some ``Pure.pure => plain `Workflow.TestingFrame.keeps_pure_snd
    | true, some ``Prod.mk => plain `Workflow.TestingFrame.keeps_pair_snd
    | true, some ``Workflow.emit => lemma `Workflow.C5Testing.MKeeps.emit'
    | false, some ``Workflow.tellTestingBoundOnce => lemma `Workflow.C5Testing.MKeeps.tellTestingBoundOnce
    | false, some ``Workflow.askTestingBound => lemma `Workflow.C5Testing.MKeeps.askTestingBound
    | false, some ``Workflow.testingWaits => lemma `Workflow.C5Testing.MKeeps.testingWaits
    | false, some ``Workflow.tellTestingOnMain => lemma `Workflow.C5Testing.MKeeps.tellTestingOnMain
    | false, some ``Workflow.moveOn => lemma `Workflow.C5Testing.MKeeps.moved_moveOn
    | false, some ``Workflow.returnWork => lemma `Workflow.C5Testing.MKeeps.moved_returnWork
    | _, _ => `(tactic| exact $(mkIdent `h)) : TacticM (TSyntax `tactic))
  evalTactic tac

set_option hygiene false in
/-- Closes every goal the writes of the decision leave: what a move read (`MovesAt`, `W` as `hW`, whether a check
fails), an emitted effect's kind, a stepping's tasks, and `K` of each write by its head (`mkeeps_step`). -/
macro "mkeeps_close" : tactic => `(tactic| repeat' (first
  | exact hW
  | exact ⟨⟨TestingFrame.of_not_not_bool ‹_›, TestingFrame.eq_of_not_bne ‹_›⟩, ne_of_not_beq ‹_›,
      TestingFrame.eq_of_not_bne ‹_›, no_main_of_len ‹_›⟩
  | exact ⟨⟨TestingFrame.of_not_not_bool ‹_›, TestingFrame.eq_of_not_bne ‹_›⟩, ne_of_not_beq ‹_›,
      TestingFrame.eq_of_not_bne ‹_›, no_main_of_not ‹_›⟩
  | exact ⟨⟨TestingFrame.of_not_not_bool ‹_›, TestingFrame.eq_of_not_bne ‹_›⟩, ne_of_not_beq ‹_›,
      TestingFrame.eq_of_not_bne ‹_›, no_main_of_not_emit ‹_›⟩
  | exact nil_of_len_beq ‹_›
  | exact ne_nil_of_len_beq ‹_›
  | exact Or.inl rfl
  | exact Or.inr (Or.inl rfl)
  | exact Or.inr (Or.inr rfl)
  | rfl
  | mkeeps_step))

section
variable {K : Stepping → Prop} {st : Stepping} {ti : Nat} {W : Prop} (hk : MKeeps K st ti W)
include hk

/-- The testing decision keeps every property each of its writes keeps, its move read with what the decision read
before it moved (`MKeeps`). -/
theorem MKeeps.decideTesting (hW : W) (h : K st) (cause : String) : K (Workflow.decideTesting st ti cause).2 := by
  unfold Workflow.decideTesting
  simp only [Id.run_bind, Id.run_pure, ↓TestingFrame.pairMatchT]
  repeat' (apply TestingFrame.keeps_ite_snd <;> intro)
  all_goals try simp only [Id.run_pure]
  all_goals mkeeps_close

end

/-- One task's step of the `testing` event keeps every property each write of its decision keeps, its move read with
what the decision read and the event's wait matched (`MKeeps`). -/
theorem MKeeps.testingEventStep {K : Stepping → Prop} {st : Stepping} {ti : Nat} {e : TestingEvent}
    (hk : MKeeps K st ti (WaitMatches st ti e)) (h : K st) : K (Workflow.testingEventStep st ti e).2 := by
  unfold Workflow.testingEventStep
  simp only [Id.run_bind, Id.run_pure, ↓TestingFrame.pairMatchT]
  repeat' (with_reducible apply TestingFrame.keeps_ite_snd <;> intro)
  all_goals try simp only [Id.run_pure]
  all_goals first
    | exact h
    | exact hk.tellTestingBoundOnce h _ _ _ _
    | exact hk.decideTesting (waitMatches_same ‹_›) h _
    | exact hk.decideTesting (waitMatches_other ‹_›) h _
    | (apply TestingFrame.keeps_run_snd
       first
         | exact hk.decideTesting (waitMatches_same ‹_›) h _
         | exact hk.decideTesting (waitMatches_other ‹_›) h _)

/-! #### `TReach`: a taken report's path with its testing decision's guard -/

/-- `C5Reach.ReachAt` with the guard of the report's own testing decision: `decideTesting` decides a tester's report
that states a check states serial (`statesDecide`). -/
inductive TReach (s : State) (t : Core.Time) (r : Report) : Stepping → Prop
  | pre {st : Stepping} : C5Reach.Pre s t r st → TReach s t r st
  | moveOn {st : Stepping} (c : Handoff) (n : Notice) (w : StepRecord) : C5Reach.Pre s t r st →
      TReach s t r (moveOn st (Case.index s r) c n w)
  | returnWork {st : Stepping} (c : Handoff) (reason : String) (n : Notice) (w : StepRecord) :
      C5Reach.Pre s t r st → TReach s t r (returnWork st (Case.index s r) r.returnTo c reason n w)
  | settleRound {st : Stepping} (row : Row) (before : Round) (at' : Core.Time) (c : Handoff) (n : Notice)
      (w : StepRecord) : C5Reach.Pre s t r st → TReach s t r (settleRound st (Case.index s r) row before at' c n w)
  | testing {st : Stepping} : statesDecide r = true → C5Reach.Pre s t r st →
      TReach s t r (decideTesting st (Case.index s r) testingCauseReport).2
  | plain {st : Stepping} (f : Effect) : Quiet f → TReach s t r st → TReach s t r (emit st f).2
  | ite {a b : Stepping} {p : Prop} [Decidable p] : TReach s t r a → TReach s t r b →
      TReach s t r (if p then a else b)

theorem TReach.reachAt {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : TReach s t r st) :
    C5Reach.ReachAt s t r st := by
  induction h with
  | pre hp => exact C5Reach.ReachAt.pre hp
  | moveOn c n w hp => exact C5Reach.ReachAt.moveOn c n w hp
  | returnWork c reason n w hp => exact C5Reach.ReachAt.returnWork c reason n w hp
  | settleRound row before at' c n w hp => exact C5Reach.ReachAt.settleRound row before at' c n w hp
  | testing _ hp => exact C5Reach.ReachAt.testing hp
  | plain f hq _ ih => exact C5Reach.ReachAt.plain f hq ih
  | ite _ _ iha ihb => exact C5Reach.ReachAt.ite iha ihb

/-- The output of a taken report: a `TReach` stepping, after the attestations settle. -/
def TFinishes (s : State) (t : Core.Time) (r : Report) (out : State × List Effect) : Prop :=
  ∃ st, TReach s t r st ∧ out = ((settleAttestations st).s, (settleAttestations st).effects)

theorem tfinishes_ite {s : State} {t : Core.Time} {r : Report} {p : Prop} [Decidable p]
    {a b : Id (State × List Effect)} (ha : p → TFinishes s t r a.run) (hb : ¬ p → TFinishes s t r b.run) :
    TFinishes s t r (if p then a else b).run := by
  split
  · exact ha ‹_›
  · exact hb ‹_›

theorem tfinishes_settle {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : TReach s t r st) :
    TFinishes s t r (pure (report.settleStep st) : Id (State × List Effect)).run := ⟨st, h, rfl⟩

theorem tfinishes_settle' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : TReach s t r st) :
    TFinishes s t r (report.settleStep st) := ⟨st, h, rfl⟩

theorem TReach.plain' {s : State} {t : Core.Time} {r : Report} {st : Stepping} {f : Effect}
    (h : TReach s t r st) (hq : Quiet f) : TReach s t r (emit st f).2 := TReach.plain f hq h

theorem treach_ite {s : State} {t : Core.Time} {r : Report} {a b : Stepping} {p : Prop} [Decidable p]
    (ha : p → TReach s t r a) (hb : ¬ p → TReach s t r b) : TReach s t r (if p then a else b) := by
  split
  · exact ha ‹_›
  · exact hb ‹_›

/-- The guard of `report`'s testing branch: the report's task stands at testing, and the report states a check states
serial of a testing step. -/
theorem statesDecide_of {a b : Bool} {r : Report} (h : (a && (statesDecide r && b)) = true) : statesDecide r = true := by
  simp only [Bool.and_eq_true] at h
  exact h.2.1

open Lean Elab Tactic Meta in
/-- One step of `TReach` or `C5Reach.Pre` by the head of the stepping the goal names (`C5Reach.reach_at_step`), each
branch reading its condition. -/
elab "treach_step" : tactic => do
  let tgt ← instantiateMVars (← getMainTarget)
  let pre := tgt.getAppFn.constName? == some ``Workflow.C5Reach.Pre
  unless pre || tgt.getAppFn.constName? == some ``Workflow.C5Testing.TReach do
    throwError "treach_step: no step for {tgt}"
  let x := tgt.appArg!
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let plainStep : TacticM (TSyntax `tactic) := do
    let inner := match x with
      | .proj _ _ e => e
      | _ => x.appArg!
    if !pre && inner.getAppFn.constName? == some ``Workflow.decideTesting then
      return ← `(tactic| apply TReach.testing)
    let f ← Term.exprToSyntax inner.appArg!
    if pre then `(tactic| refine C5Reach.Pre.plain' (f := $f) ?_ (Workflow.quiet_of rfl))
    else `(tactic| refine TReach.plain' (f := $f) ?_ (Workflow.quiet_of rfl))
  let ctor ← (match n, pre with
    | some ``ite, true => `(tactic| apply C5Reach.Pre.ite)
    | some ``ite, false => `(tactic| refine treach_ite (fun _ => ?_) (fun _ => ?_))
    | some ``Prod.snd, _ => plainStep
    | some ``Workflow.moveOn, false => `(tactic| apply TReach.moveOn)
    | some ``Workflow.returnWork, false => `(tactic| apply TReach.returnWork)
    | some ``Workflow.settleRound, false => `(tactic| apply TReach.settleRound)
    | _, false => `(tactic| apply TReach.pre)
    | some ``Workflow.tellLateReview, true => `(tactic| apply C5Reach.Pre.lateReview)
    | some ``Workflow.tellPullRequestAtAnotherHead, true => `(tactic| apply C5Reach.Pre.pullRequest)
    | some ``Workflow.keepAttestations, true => `(tactic| apply C5Reach.Pre.keep)
    | some ``Workflow.mergerCompleted, true => `(tactic| apply C5Reach.Pre.merger)
    | some ``Workflow.Stepping.mk, true => `(tactic| apply C5Reach.Pre.rows)
    | _, true => throwError "treach_step: no constructor for {x.getAppFn}" : TacticM (TSyntax `tactic))
  evalTactic ctor

set_option maxHeartbeats 1000000 in
/-- `report_tfinishes` where the report is of the task's current run. -/
theorem report_tfinishes_current {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : Current s r) :
    TFinishes s t r (report s t r) := by
  obtain ⟨hJ, hR⟩ := h
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  have fc : Case.current s r = true := hC
  have hsite : site s r = (Case.task s r).«at» := by simp only [site, fc, ↓reduceIte]
  rw [hsite] at l2
  simp only [Case.late, fc, Bool.true_and] at l3 l4 l7 l8
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, report]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_entry hJ.entry_bools, ↓ite_return l2, Bool.false_eq_true, ↓reduceIte,
    Bool.not_true, Bool.true_and, Bool.false_and, f0, g1, g2, g3, fc, l1, l3, l4, l5, l6, l7, l8, fwk]
  repeat' (first | (intro _) | with_reducible apply tfinishes_ite)
  all_goals first | with_reducible apply tfinishes_settle | with_reducible apply tfinishes_settle'
  all_goals repeat' treach_step
  all_goals first
    | (apply C5Reach.Pre.base'; rfl)
    | exact statesDecide_of ‹_›

set_option maxHeartbeats 1000000 in
/-- `report_tfinishes` where the report is not of the task's current run: it decides no testing. -/
theorem report_tfinishes_left {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : ¬ Current s r) :
    TFinishes s t r (report s t r) := by
  obtain ⟨hJ, hR⟩ := h
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  have fc : Case.current s r = false := Bool.eq_false_iff.mpr hC
  have hlf := RefusedLater.left hR hC
  have hsite : site s r = stepOfRole (Case.task s r) r.role := by simp only [site, fc, Bool.false_eq_true, ↓reduceIte]
  rw [hsite] at l2
  simp only [Case.late, fc, Bool.false_and, Bool.not_false, Bool.true_and] at l3 l4 l7 l8
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, report]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_entry hJ.entry_bools, ↓ite_return l2, Bool.false_eq_true, ↓reduceIte,
    Bool.not_true, Bool.not_false, Bool.false_and, Bool.and_false, Id.run_pure, f0, g1, g2, g3, fc, l1,
    l3, l4, l5, l6, l8, fwk, hlf]
  repeat' (first | (intro _) | with_reducible apply tfinishes_ite)
  all_goals first | with_reducible apply tfinishes_settle | with_reducible apply tfinishes_settle'
  all_goals repeat' treach_step
  all_goals (apply C5Reach.Pre.base'; rfl)

/-- A taken report's output is a `TReach` stepping, settled. -/
theorem report_tfinishes {s : State} {t : Core.Time} {r : Report} (h : Taken s r) :
    TFinishes s t r (report s t r) := by
  by_cases hC : Current s r
  · exact report_tfinishes_current h hC
  · exact report_tfinishes_left h hC

end C5Testing

end Workflow
