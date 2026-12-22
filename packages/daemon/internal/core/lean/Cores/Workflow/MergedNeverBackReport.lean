import Cores.Workflow.MergedNeverBack
import Cores.Workflow.MergedNeverBackWalk

/-!
# The walk from each event's input

Every event of the copy's `step` but the hand-off of a start (`awaitAgent`, `MergedNeverBackStep.lean`, whose case
split reads `Proofs.lean`): its output is a stepping the walk (`MergedNeverBackWalk.lean`) reached from the input
(`MOut`). A taken report reaches its move through `MReach`, which keeps the branch it takes.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open MergedNeverBack

namespace MergedNeverBack

/-- What the statement reads of a step's output: a stepping whose state it is, which the walk reached from the
input with each task on main that the step's settle rejoined rejoined in the reference (`RejoinRef`, LEGION 2026-12-18
20:16Z). -/
def MOut (s : State) (out : State × List Effect) : Prop :=
  ∃ x : Stepping, ∃ r : List Task, out.1 = x.s ∧ RejoinRef s.tasks r ∧
    KeepsMerged { s := { s with tasks := r }, effects := [], «at» := 0 } x

theorem mout_same {s : State} (hN : (s.tasks.map (·.id)).Nodup) (E : List Effect) : MOut s (s, E) :=
  ⟨{ s, effects := E, «at» := 0 }, s.tasks, rfl, RejoinRef.refl _, (KeepsMerged.refl _ hN).ref rfl⟩

theorem mout_keeps {s : State} {t : Core.Time} {X : Stepping} (h : KeepsMerged { s, effects := [], «at» := t } X) :
    MOut s (X.s, X.effects) :=
  ⟨X, s.tasks, rfl, RejoinRef.refl _, h.ref rfl⟩

/-- An output the walk reached from a reference with some tasks on main rejoined. -/
theorem mout_keepsR {s : State} {t : Core.Time} {X : Stepping} {r : List Task} (hr : RejoinRef s.tasks r)
    (h : KeepsMerged (withTasks { s, effects := [], «at» := t } r) X) : MOut s (X.s, X.effects) :=
  ⟨X, r, rfl, hr, h.ref rfl⟩

/-- An output whose state keeps the input's tasks. -/
theorem mout_state {s : State} (hN : (s.tasks.map (·.id)).Nodup) (S : State) (E : List Effect)
    (hS : S.tasks = s.tasks) : MOut s (S, E) :=
  ⟨{ s := S, effects := E, «at» := 0 }, s.tasks, rfl, RejoinRef.refl _,
    (KeepsMerged.mk (KeepsMerged.refl { s, effects := [], «at» := 0 } hN) hS).ref rfl⟩

/-- The task an agent's wait readies runs. -/
theorem agentWaitReady_running {s : State} {i : Nat} (h : agentWaitReady s i = true) :
    (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD i default).task).1 default).state = TaskRunning := by
  unfold agentWaitReady at h
  simp only [Id.run_bind] at h
  generalize taskIndex s.tasks (s.agentWaiters.getD i default).task = p at h ⊢
  obtain ⟨ti, ok⟩ := p
  dsimp only at h ⊢
  split at h
  · exact absurd h (by simp)
  · rename_i hc
    simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Decidable.not_not] at hc
    exact hc.1.1.2

theorem ready_of_guard {b c : Bool} (h : ¬ (b || !c) = true) : c = true := by
  cases b <;> cases c <;> simp_all

/-- The reference does not hold the task an agent's wait readies on main and passed. -/
theorem low_of_ready {a y : Stepping} (hy : KeepsMerged a y) {i : Nat} (h : agentWaitReady y.s i = true) :
    Low a.s (taskIndex a.s.tasks (y.s.agentWaiters.getD i default).task).1 := by
  rw [← hy.index]
  exact TaskOK.low_of (hy.task _) (stepsPassed_running (agentWaitReady_running h))

end MergedNeverBack

/-! ## The events that start or hold a running task, end runs, or close owed tasks -/

private theorem keepsMerged_startMemberWait {a x : Stepping} {ti i : Nat} (h : KeepsMerged a x)
    (hm : memberStanding (x.s.tasks.getD ti default) (x.s.agentWaiters.getD i default).place = true) :
    KeepsMerged a (startMemberWait x ti i) := by
  obtain ⟨-, -, hg, hp⟩ := memberStanding_parts hm
  have hph := (isStepPlace_eq_true (mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hp)).2.2
  unfold startMemberWait
  exact KeepsMerged.mk
    (KeepsMerged.enterReady_step (KeepsMerged.mk (KeepsMerged.removeAgentWait (KeepsMerged.emit h)) rfl) hph) rfl

theorem mout_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hN : (s.tasks.map (·.id)).Nodup) : MOut s (agentAvailable s at_ g point) := by
  unfold agentAvailable
  split
  · exact mout_same hN []
  · simp only [Id.run_bind, id_bind, id_pure, id_run]
    repeat' split
    all_goals first
      | exact mout_same hN []
      | (refine mout_keeps (t := at_) ?_
         repeat' first
           | exact keepsMerged_startMemberWait (by assumption) (by assumption)
           | km_step)
    all_goals exact MergedNeverBack.low_of_ready (by assumption) (MergedNeverBack.ready_of_guard (by assumption))

theorem mout_delivered (s : State) (e : Core.EffectID) (hN : (s.tasks.map (·.id)).Nodup) :
    MOut s ((closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e) Core.Delivered).s,
      (closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e) Core.Delivered).effects) :=
  mout_keeps (KeepsMerged.closeOwed (KeepsMerged.refl _ hN))

theorem mout_settleStart (s : State) (at_ : Core.Time) (starting : StartPlace) (hN : (s.tasks.map (·.id)).Nodup) :
    MOut s (settleStart s at_ starting) := by
  unfold settleStart
  exact mout_keeps (KeepsMerged.endOverRuns (KeepsMerged.refl _ hN))

/-! ## A taken report: rule 17's writes, then at most one move of its own task, which runs at a step of its line -/

namespace MergedNeverBack

/-- A task that stands at a phase of a step stands at a place of its line (`Proofs.stepAt_ok_of_standing`, which this
module does not import). -/
theorem stepAt_ok_of_standing {T : Task} {X : Phase} (h : standing T = X) (hX : X ≠ Admitted) (hH : X ≠ Held)
    (hA : X ≠ AwaitingChildren) (hV : X ≠ Verifying) (hD : X ≠ Done) : (stepAt T T.«at»).2 = true := by
  unfold standing at h
  split at h
  · rcases hs : stepAt T T.«at» with ⟨step, ok⟩
    rw [hs] at h
    cases ok
    · exact absurd h.symm hX
    · rfl
  · split at h
    · exact absurd h.symm hH
    · split at h
      · exact absurd h.symm hA
      · split at h
        · exact absurd h.symm hV
        · exact absurd h.symm hD

/-- The report's task runs at a step of its line: what a move of it needs (`KeepsMerged.moveOn`). -/
def Moves (s : State) (r : Report) : Prop :=
  (Case.task s r).state = TaskRunning ∧ (stepAt (Case.task s r) (Case.task s r).«at»).2 = true

/-- `C5Reach.ReachAt` with what each move needs: the task runs at a step of its line, and a return names a task not on
main. -/
inductive MReach (s : State) (t : Core.Time) (r : Report) : Stepping → Prop
  | pre {st : Stepping} : C5Reach.Pre s t r st → MReach s t r st
  | moveOn {st : Stepping} (c : Handoff) (n : Notice) (w : StepRecord) : Moves s r → C5Reach.Pre s t r st →
      MReach s t r (moveOn st (Case.index s r) c n w)
  | returnWork {st : Stepping} (c : Handoff) (reason : String) (n : Notice) (w : StepRecord) : Moves s r →
      onMain (Case.task s r) = false → C5Reach.Pre s t r st →
      MReach s t r (returnWork st (Case.index s r) r.returnTo c reason n w)
  | settleRound {st : Stepping} (row : Row) (before : Round) (at' : Core.Time) (c : Handoff) (n : Notice)
      (w : StepRecord) : Moves s r → C5Reach.Pre s t r st →
      MReach s t r (settleRound st (Case.index s r) row before at' c n w)
  | plain {st : Stepping} (f : Effect) : Quiet f → MReach s t r st → MReach s t r (emit st f).2
  | ite {a b : Stepping} {p : Prop} [Decidable p] : MReach s t r a → MReach s t r b →
      MReach s t r (if p then a else b)

/-- The output of a taken report: an `MReach` stepping, after the attestations settle. -/
def MFinishes (s : State) (t : Core.Time) (r : Report) (out : State × List Effect) : Prop :=
  ∃ st, MReach s t r st ∧ out = ((settleAttestations st).s, (settleAttestations st).effects)

theorem mfinishes_ite {s : State} {t : Core.Time} {r : Report} {p : Prop} [Decidable p]
    {a b : Id Stepping} (ha : p → MFinishes s t r a.run.out) (hb : ¬ p → MFinishes s t r b.run.out) :
    MFinishes s t r (if p then a else b).run.out := by
  split
  · exact ha ‹_›
  · exact hb ‹_›

theorem mfinishes_settle {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : MReach s t r st) :
    MFinishes s t r (pure (reportOn.settleStep st) : Id Stepping).run.out := ⟨st, h, rfl⟩

theorem mfinishes_settle' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : MReach s t r st) :
    MFinishes s t r (reportOn.settleStep st).out := ⟨st, h, rfl⟩

theorem MReach.plain' {s : State} {t : Core.Time} {r : Report} {st : Stepping} {f : Effect}
    (h : MReach s t r st) (hq : Quiet f) : MReach s t r (emit st f).2 := MReach.plain f hq h

/-- A task that stands at the phase of a step, and has not passed, runs at a step of its line. -/
theorem moves_of_standing {s : State} {r : Report} (hp : ((Case.task s r).state == TaskPassed) = false)
    (h : standing (Case.task s r) = Planning ∨ standing (Case.task s r) = Retro ∨
      standing (Case.task s r) = Implementing ∨ standing (Case.task s r) = Testing ∨
      standing (Case.task s r) = StepPhase ∨ standing (Case.task s r) = Reviewing) : Moves s r := by
  have hok : (stepAt (Case.task s r) (Case.task s r).«at»).2 = true := by
    rcases h with h | h | h | h | h | h <;>
      exact stepAt_ok_of_standing h (by decide) (by decide) (by decide) (by decide) (by decide)
  refine ⟨?_, hok⟩
  have hs : standing (Case.task s r) ≠ Admitted ∧ standing (Case.task s r) ≠ Held ∧
      standing (Case.task s r) ≠ AwaitingChildren ∧ standing (Case.task s r) ≠ Verifying ∧
      standing (Case.task s r) ≠ Done := by
    rcases h with h | h | h | h | h | h <;> rw [h] <;> decide
  revert hs hp
  unfold standing
  generalize Case.task s r = T
  intro hp hs
  simp only [beq_eq_false_iff_ne, ne_eq] at hp
  split at hs
  · rename_i hc
    simp only [Bool.or_eq_true, beq_iff_eq] at hc
    rcases hc with hc | hc
    · exact hc
    · exact absurd hc hp
  · split at hs
    · exact absurd rfl hs.2.1
    · split at hs
      · exact absurd rfl hs.2.2.1
      · split at hs
        · exact absurd rfl hs.2.2.2.1
        · exact absurd rfl hs.2.2.2.2

theorem mreach_ite {s : State} {t : Core.Time} {r : Report} {a b : Stepping} {p : Prop} [Decidable p]
    (ha : p → MReach s t r a) (hb : ¬ p → MReach s t r b) : MReach s t r (if p then a else b) := by
  split
  · exact ha ‹_›
  · exact hb ‹_›

open Lean Elab Tactic Meta in
/-- One step of `MReach` or `C5Reach.Pre` by the head of the stepping the goal names: `C5Reach.reach_at_step` with
`MReach`'s moves. -/
elab "mreach_step" : tactic => do
  let tgt ← instantiateMVars (← getMainTarget)
  let pre := tgt.getAppFn.constName? == some ``Workflow.C5Reach.Pre
  unless pre || tgt.getAppFn.constName? == some ``Workflow.MergedNeverBack.MReach do
    throwError "mreach_step: no step for {tgt}"
  let x := tgt.appArg!
  let n := match x with
    | .proj ``Prod 1 _ => some ``Prod.snd
    | _ => x.getAppFn.constName?
  let plainStep : TacticM (TSyntax `tactic) := do
    let inner := match x with
      | .proj _ _ e => e
      | _ => x.appArg!
    let f ← Term.exprToSyntax inner.appArg!
    if pre then `(tactic| refine C5Reach.Pre.plain' (f := $f) ?_ (Workflow.quiet_of rfl))
    else `(tactic| refine MReach.plain' (f := $f) ?_ (Workflow.quiet_of rfl))
  let ctor ← (match n, pre with
    | some ``ite, true => `(tactic| apply C5Reach.Pre.ite)
    | some ``ite, false => `(tactic| refine mreach_ite (fun _ => ?_) (fun _ => ?_))
    | some ``Prod.snd, _ => plainStep
    | some ``Workflow.moveOn, false => `(tactic| apply MReach.moveOn)
    | some ``Workflow.returnWork, false => `(tactic| apply MReach.returnWork)
    | some ``Workflow.settleRound, false => `(tactic| apply MReach.settleRound)
    | _, false => `(tactic| apply MReach.pre)
    | some ``Workflow.tellLateReview, true => `(tactic| apply C5Reach.Pre.lateReview)
    | some ``Workflow.tellPullRequestAtAnotherHead, true => `(tactic| apply C5Reach.Pre.pullRequest)
    | some ``Workflow.keepAttestations, true => `(tactic| apply C5Reach.Pre.keep)
    | some ``Workflow.mergerCompleted, true => `(tactic| apply C5Reach.Pre.merger)
    | some ``Workflow.Stepping.mk, true => `(tactic| apply C5Reach.Pre.rows)
    | _, true => throwError "mreach_step: no constructor for {x.getAppFn}" : TacticM (TSyntax `tactic))
  evalTactic ctor

/-- The steps' phases a move reads. -/
def StepPhaseOf (p : Phase) : Prop :=
  p = Planning ∨ p = Retro ∨ p = Implementing ∨ p = Testing ∨ p = StepPhase ∨ p = Reviewing

instance (p : Phase) : Decidable (StepPhaseOf p) := by unfold StepPhaseOf; infer_instance

theorem moves_of_one {s : State} {r : Report} (hg : ((Case.task s r).state == TaskPassed) = false) {p : Phase}
    (h : (standing (Case.task s r) == p) = true) (hp : StepPhaseOf p) : Moves s r := by
  have e : standing (Case.task s r) = p := by simpa using h
  rw [← e] at hp
  exact moves_of_standing hg hp

theorem moves_of_two {s : State} {r : Report} (hg : ((Case.task s r).state == TaskPassed) = false) {p q : Phase}
    (h : (standing (Case.task s r) == p || standing (Case.task s r) == q) = true) (hp : StepPhaseOf p)
    (hq : StepPhaseOf q) : Moves s r := by
  simp only [Bool.or_eq_true] at h
  rcases h with h | h
  · exact moves_of_one hg h hp
  · exact moves_of_one hg h hq

/-- A current failure of a task's own test or step that the copy takes names a task not on main: the fixed copy
refuses it otherwise (`ownOnMainFailure`, LEGION's rules of 2026-12-17 22:52Z and 2026-12-18 00:51Z). -/
theorem notMerged_of_fail {s : State} {r : Report} (hR : ¬ RefusedLater s r) (hC : Case.current s r = true)
    (hs : (standing (Case.task s r) == Testing || standing (Case.task s r) == StepPhase) = true)
    (hv : (r.verdict == VerdictFail) = true) : onMain (Case.task s r) = false := by
  cases hm : onMain (Case.task s r)
  · rfl
  · exfalso
    apply hR
    refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ?_))))
    have hO : Case.current s r = true ∧ AttestRules.OwnOnMain (Case.task s r) (Case.row s r) r := by
      simp only [Bool.or_eq_true, beq_iff_eq] at hs hv
      exact ⟨hC, hm, Or.inl ⟨hs, hv⟩⟩
    show AttestRules.attestCode s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r)
      (Case.late s r) ≠ ""
    unfold AttestRules.attestCode
    split
    · decide
    · exact absurd hO ‹_›

set_option maxHeartbeats 1000000 in
/-- A taken report of the task's current run: an `MReach` stepping, settled. -/
theorem report_mfinishes_current {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : Current s r) :
    MFinishes s t r (reportOn { s, effects := [], «at» := t } r).out := by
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
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, reportOn]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_worker fw1 fw2, ↓ite_entry hJ.entry_bools, ↓ite_return l2,
    Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and, Bool.and_true,
    Bool.false_and, Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false, Bool.and_self,
    bne_self_eq_false, Option.isSome_none, Option.any_none, f0, g1, g2, g3, fc, l1, l3, l4, l5, l6, l7, l8, fwk]
  repeat' (first | (intro _) | with_reducible apply mfinishes_ite)
  all_goals first | with_reducible apply mfinishes_settle | with_reducible apply mfinishes_settle'
  all_goals repeat' mreach_step
  all_goals first
    | (apply C5Reach.Pre.base'; rfl)
    | exact moves_of_one g3 ‹_› (by decide)
    | exact moves_of_two g3 ‹_› (by decide) (by decide)
    | skip
  all_goals exact notMerged_of_fail hR fc ‹_› ‹_›

set_option maxHeartbeats 1000000 in
/-- A taken report that is not of the task's current run: rule 17's writes alone, settled. -/
theorem report_mfinishes_left {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : ¬ Current s r) :
    MFinishes s t r (reportOn { s, effects := [], «at» := t } r).out := by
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
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, ite_app2, reportOn]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_worker fw1 fw2, ↓ite_entry hJ.entry_bools, ↓ite_return l2,
    Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and, Bool.and_true,
    Bool.false_and, Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false, Bool.and_self,
    bne_self_eq_false, Option.isSome_none, Option.any_none, f0, g1, g2, g3, fc, l1, l3, l4, l5, l6, l7, l8, fwk, hlf]
  repeat' (first | (intro _) | with_reducible apply mfinishes_ite)
  all_goals first | with_reducible apply mfinishes_settle | with_reducible apply mfinishes_settle'
  all_goals repeat' mreach_step
  all_goals (apply C5Reach.Pre.base'; rfl)

theorem report_mfinishes {s : State} {t : Core.Time} {r : Report} (h : Taken s r) :
    MFinishes s t r (reportOn { s, effects := [], «at» := t } r).out := by
  by_cases hC : Current s r
  · exact report_mfinishes_current h hC
  · exact report_mfinishes_left h hC

/-- Rule 17's writes keep every task's place, line, state and merge: the walk holds of them. -/
theorem pre_keeps {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hN : (s.tasks.map (·.id)).Nodup)
    (h : C5Reach.Pre s t r st) : KeepsMerged { s, effects := [], «at» := t } st := by
  induction h with
  | base row g h =>
    subst h
    unfold takenWith
    rw [closeOwed_eq]
    exact KeepsMerged.mk (KeepsMerged.refl _ hN) rfl
  | keep _ _ _ ih => exact KeepsMerged.keepAttestations ih
  | merger _ _ ih =>
    unfold mergerCompleted
    dsimp only
    rw [emit_eq]
    exact KeepsMerged.mk ih rfl
  | plain f hq hp ih =>
    rw [emit_eq]
    exact KeepsMerged.mk ih rfl
  | rows rows hp ih => exact KeepsMerged.mk ih rfl
  | lateReview ti entry c row hp ih => exact KeepsMerged.tellLateReview ih
  | pullRequest T commit pr hp ih => exact KeepsMerged.tellPullRequestAtAnotherHead ih
  | ite _ _ iha ihb =>
    split
    · exact iha
    · exact ihb

/-- A move of the report's task, from rule 17's writes: what `KeepsMerged.moveOn` reads of it. -/
theorem move_facts {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hc : Rows.Contract s)
    (hO : (taskIndex s.tasks (scopeTask s r)).2 = true) (hm : Moves s r) (hp : C5Reach.Pre s t r st) :
    Case.index s r < st.s.tasks.length ∧ Low s (Case.index s r) ∧
      (stepAt (st.s.tasks.getD (Case.index s r) default) (st.s.tasks.getD (Case.index s r) default).«at»).2 = true ∧
      (st.s.tasks.getD (Case.index s r) default).line.length < 2 ^ 62 := by
  have hK := C5Reach.Pre.kept hp
  obtain ⟨-, hat, hline⟩ := hK.getD (Case.index s r)
  have hti : Case.index s r < s.tasks.length := (C5Frames.taskIndex_found hO).1
  have hlen : st.s.tasks.length = s.tasks.length := by
    have := congrArg List.length hK.1; simpa [C5Reach.Places] using this
  refine ⟨by rw [hlen]; exact hti, TaskOK.low_of (TaskOK.refl s _) (stepsPassed_running hm.1), ?_, ?_⟩
  · rw [hat, Rows.stepAt_congr hline]; exact hm.2
  · rw [hline]; exact hc.2.2 _ (Rows.getD_mem hti)

/-- An `MReach` stepping is one the walk reached from the report's input. -/
theorem mreach_keeps {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hc : Rows.Contract s)
    (hO : (taskIndex s.tasks (scopeTask s r)).2 = true) (h : MReach s t r st) :
    KeepsMerged { s, effects := [], «at» := t } st := by
  induction h with
  | pre hp => exact pre_keeps hc.1 hp
  | moveOn c n w hm hp =>
    obtain ⟨hti, hl, hok, hN⟩ := move_facts hc hO hm hp
    exact KeepsMerged.moveOn (pre_keeps hc.1 hp) hti hl hok hN
  | returnWork c reason n w hm hnm hp =>
    obtain ⟨hti, -, -, -⟩ := move_facts hc hO hm hp
    have hk := pre_keeps hc.1 hp
    refine KeepsMerged.returnWork hk hti (Bool.eq_false_iff.2 fun e => ?_)
    have := onMain_follows (hk.task _).1 e
    exact absurd (this.symm.trans hnm) (by decide)
  | settleRound row before at' c n w hm hp =>
    obtain ⟨hti, hl, hok, hN⟩ := move_facts hc hO hm hp
    exact KeepsMerged.settleRound (pre_keeps hc.1 hp) hti hl hok hN
  | plain f _ _ ih =>
    rw [emit_eq]
    exact KeepsMerged.mk ih rfl
  | ite _ _ iha ihb =>
    split
    · exact iha
    · exact ihb

theorem mout_refuse {s : State} {t : Core.Time} {X : Stepping} {status : Int64} {code w : String}
    (h : KeepsMerged { s, effects := [], «at» := t } X) : MOut s (refuse X status code w) := by
  unfold refuse
  exact mout_keeps (KeepsMerged.emit h)

theorem mout_refuseSpent {s : State} {t : Core.Time} {X : Stepping} {r : Report} {code w : String}
    (h : KeepsMerged { s, effects := [], «at» := t } X) : MOut s (refuseSpent X r code w) :=
  mout_refuse (KeepsMerged.spend h)

/-- A report read without a group's take. -/
private theorem mout_reportOn (s : State) (t : Core.Time) (r : Report) (hc : Rows.Contract s) :
    MOut s (reportOn { s, effects := [], «at» := t } r).out := by
  have hN := hc.1
  have hk : KeepsMerged { s, effects := [], «at» := t } { s, effects := [], «at» := t } := KeepsMerged.refl _ hN
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [reportOn_invalidReturnTo h]; exact mout_refuse hk
  · rw [reportOn_noRun h]
    obtain ⟨code, w, h1⟩ :=
      servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [h1]; exact mout_refuse hk
  · obtain ⟨w, hw⟩ := reportOn_stale (t := t) (g := none) h; rw [hw]; exact mout_refuseSpent hk
  · obtain ⟨code, w, hw⟩ := reportOn_noTask (t := t) (g := none) h; rw [hw]; exact mout_refuseSpent hk
  · obtain ⟨w, hw⟩ := reportOn_author (t := t) (g := none) h; rw [hw]; exact mout_refuse hk
  · obtain ⟨w, hw⟩ := reportOn_superseded (t := t) (g := none) h; rw [hw]; exact mout_refuse hk
  · obtain ⟨code, w, hw⟩ := reportOn_ahead (t := t) (g := none) h; rw [hw]; exact mout_refuse hk
  · obtain ⟨w, hw⟩ := reportOn_behind (t := t) (g := none) h; rw [hw]
    exact mout_refuse (km_ite (km_ite (KeepsMerged.emit hk) (KeepsMerged.owe hk)) hk)
  · obtain ⟨w, hw⟩ := reportOn_stalePlace (t := t) (g := none) h; rw [hw]; exact mout_refuse hk
  · rcases reportOn_later (t := t) (g := none) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]; exact mout_refuseSpent hk
    · rw [hw]; exact mout_refuse hk
  · obtain ⟨st, hR, hout⟩ := report_mfinishes (t := t) h
    rw [hout]
    obtain ⟨r, hr, hk⟩ := KeepsMerged.settleAttestations (mreach_keeps hc (OfTask.bools h.1.1.1).2.1 hR) hc.2.2
    exact mout_keepsR hr hk

private theorem keeps_line_bound {s : State} {x : Stepping} {t : Core.Time}
    (h : KeepsMerged { s, effects := [], «at» := t } x) (hc : Rows.Contract s) (i : Nat) :
    (x.s.tasks.getD i default).line.length < 2 ^ 62 := by
  rw [(core_eq (h.task i).1.1).2.2]
  by_cases hi : i < s.tasks.length
  · exact hc.2.2 _ (Rows.getD_mem hi)
  · rw [getD_default_of_le (Nat.le_of_not_gt hi)]
    decide

private theorem mout_memberReport (s : State) (t : Core.Time) (r : Report) (hc : Rows.Contract s)
    (ti : Nat) (m : Int64) :
    MOut s (afterMemberReport (reportOn (memberStart s t ti m) r) ti
      (s.tasks.getD ti default).«at» s.agentWaiters).out := by
  let X := reportOn (memberStart s t ti m) r
  let A := afterTake X ti (s.tasks.getD ti default).«at»
  have hk := KeepsMerged.refl ({ s, effects := [], «at» := t } : Stepping) hc.1
  have hA : KeepsMerged { s, effects := [], «at» := t } A :=
    hk.ofMemberFrame (DoneOnly.memberReport_afterTake s t r ti m).1
  have hs : ∀ id p, KeepsMerged { s, effects := [], «at» := t } (settleGroup (forgetMember A id p) ti s.agentWaiters) := by
    intro id p
    have hF := KeepsMerged.of_tasks hA (forgetMember_tasks A id p)
    exact hF.settleGroup (keeps_line_bound hF hc ti) s.agentWaiters
  change MOut s (afterMemberReport X ti (s.tasks.getD ti default).«at» s.agentWaiters).out
  rw [afterMemberReport_eq]
  split
  · obtain ⟨ref, hR, hK⟩ := KeepsMerged.settleAttestations (km_ite (hs _ _) hA) hc.2.2
    exact mout_keepsR hR hK
  · exact mout_keeps (km_ite (hs _ _) hA)

/-- A member is read at its own place whether it stands or supplies a late review. The group's decision and the
attestation settle run at the restored place. -/
theorem mout_report (s : State) (t : Core.Time) (r : Report) (hc : Rows.Contract s) : MOut s (report s t r) := by
  have hk := KeepsMerged.refl ({ s, effects := [], «at» := t } : Stepping) hc.1
  refine report_by_member (MOut s) (fun _ => mout_reportOn s t r hc) ?_ ?_
  · intro ti m hm h0 _
    by_cases hL : C5Frames.LateRead s r
    · rw [lateMember_reportOn (st := { s, effects := [], «at» := t }) (r := r) hL]
      exact mout_reportOn s t r hc
    · have hg : (decide (r.returnTo < 0) || r.serving == 0 || r.serving != s.generation ||
          r.generation != s.generation) = false := by
        apply Bool.eq_false_iff.mpr
        intro h
        apply hL
        simpa only [C5Frames.LateRead, Bool.or_eq_true, decide_eq_true_eq, beq_iff_eq, bne_iff_ne, or_assoc] using h
      by_cases hr : lateMemberReview s (s.tasks.getD ti default) m r = true
      · rw [lateMember_review hm h0 hg hr]
        exact mout_memberReport s t r hc ti m
      · rw [lateMember_refuse hg (by rw [reportMember_place hm h0]; exact Bool.eq_false_iff.mpr hr)]
        exact mout_refuse hk
  · intro ti m _ _ _
    exact mout_memberReport s t r hc ti m

/-- A `Settle`, from a state whose tasks meet the rows' contract: the held verifying waits are given back where nothing
verifies, the attestations settle, the runs over end, each retro held for children is released or held again, the
carried joins are asked, and the last pass returns. -/
theorem mout_settle (s : State) (at_ : Core.Time) (hc : Rows.Contract s) : MOut s (settle s at_) := by
  unfold settle
  obtain ⟨r, hr, hk⟩ := KeepsMerged.settleAttestations
    (KeepsMerged.releaseVerifying (KeepsMerged.refl { s, effects := [], «at» := at_ } hc.1)) hc.2.2
  exact mout_keepsR hr (KeepsMerged.returnLacking (KeepsMerged.joinCarried (KeepsMerged.releaseHeldRetro
    (KeepsMerged.endOverRuns hk))))

theorem low_of_merged_guard {T : Task} (h : ¬ (onMain T && stepsPassed T) = true) :
    onMain T = true → stepsPassed T = false := by
  intro hm; simpa [hm] using h

/-- The guard of a hold's end as a refusal (`pullRequestEvent`, LEGION 2026-12-18 20:12Z): the task is not on main. -/
theorem onMain_false_of_guard {T : Task} {b : Bool} (h : ¬ (onMain T || b) = true) : onMain T = false := by
  cases hm : onMain T
  · rfl
  · rw [hm] at h; exact absurd rfl h

/-- What a move of the task an own pull request's event names reads: it stands in the list at its implementation step,
so at a step of its line, and the reference does not hold it on main and passed. -/
theorem pr_facts {s : State} (hc : Rows.Contract s) {id : String}
    (h1 : ¬(!(taskIndex s.tasks id).snd || standing (s.tasks.getD (taskIndex s.tasks id).fst default) != Implementing) =
      true)
    (h2 : ¬(onMain (s.tasks.getD (taskIndex s.tasks id).fst default) &&
        stepsPassed (s.tasks.getD (taskIndex s.tasks id).fst default)) = true) :
    (taskIndex s.tasks id).1 < s.tasks.length ∧ Low s (taskIndex s.tasks id).1 ∧
      (stepAt (s.tasks.getD (taskIndex s.tasks id).1 default)
        (s.tasks.getD (taskIndex s.tasks id).1 default).«at»).2 = true ∧
      (s.tasks.getD (taskIndex s.tasks id).1 default).line.length < 2 ^ 62 := by
  simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Bool.not_eq_false, Decidable.not_not]
    at h1
  obtain ⟨hf, hs⟩ := h1
  have hti := (C5Frames.taskIndex_found hf).1
  exact ⟨hti, low_of_merged_guard h2,
    stepAt_ok_of_standing hs (by decide) (by decide) (by decide) (by decide) (by decide),
    hc.2.2 _ (Rows.getD_mem hti)⟩

private theorem keeps_groupRelease {s : State} {t : Core.Time} {ti : Nat} {tell : Bool} {T : Task}
    (hc : Rows.Contract s) (hi : ti < s.tasks.length) :
    ∀ (places : List Int64) (X : Stepping), KeepsMerged { s, effects := [], «at» := t } X →
      (X.s.tasks.getD ti default).state = TaskRunning →
      (X.s.tasks.getD ti default).line = T.line → (X.s.tasks.getD ti default).«at» = T.«at» →
      (∀ p ∈ places, isStepPlace T p = true) →
      KeepsMerged { s, effects := [], «at» := t } (releaseGroupMembers T ti tell s.agentWaiters places X)
  | [], _, h, _, _, _, _ => h.settleGroup (keeps_line_bound h hc ti) s.agentWaiters
  | p :: ps, X, h, hrun, hline, hat, hplaces => by
    simp only [releaseGroupMembers]
    split
    · let V : Stepping := { X with
          s.tasks := putTask X.s.tasks ti (memberView (X.s.tasks.getD ti default) p)
          group := some { place := p } }
      let R := releaseImplementation V ti tell
      let Z := afterTake R ti T.«at»
      have hiX : ti < X.s.tasks.length := by rw [h.2.1]; exact hi
      have hp : isStepPlace (X.s.tasks.getD ti default) p = true := by
        rw [isStepPlace_congr hline]
        exact hplaces p List.mem_cons_self
      obtain ⟨hsettle, U, hTasks, hU⟩ := releaseGroupMember_restores X ti p tell hiX hp
      have hsettle : (R.group.getD { place := 0 }).settle = false := hsettle
      have ht : Z.s.tasks = putTask X.s.tasks ti U := by
        have ht' : (afterTake R ti (X.s.tasks.getD ti default).«at»).s.tasks = putTask X.s.tasks ti U := hTasks
        simpa only [Z, hat] using ht'
      have hUOk : TaskOK s ti U :=
        TaskOK.record (h.task ti) ((h.task ti).low_of (stepsPassed_running hrun))
          (by rw [core, core, hU.id, hU.needs, hU.line]) hU.pullState hU.pullMergedIntoIssueBase
          hU.mainFact hU.pass hU.at_ hU.state
      have hZ : KeepsMerged { s, effects := [], «at» := t } Z := KeepsMerged.put h ht hUOk
      have hget : Z.s.tasks.getD ti default = U := by rw [ht, putTask, C5Frames.getD_set_self hiX]
      let res := afterMemberReport R ti T.«at» s.agentWaiters
      change KeepsMerged { s, effects := [], «at» := t }
        (if (R.group.getD { place := 0 }).reported then res
         else releaseGroupMembers T ti tell s.agentWaiters ps res)
      by_cases hr : (R.group.getD { place := 0 }).reported = true
      · rw [if_pos hr]
        unfold res
        rw [afterMemberReport_eq]
        simp only [hsettle, hr, Bool.false_eq_true, ↓reduceIte]
        let g := R.group.getD { place := 0 }
        let F := forgetMember Z (memberTaskAfter (R.s.tasks.getD ti default) g T.«at»).id g.place
        have hForget : KeepsMerged { s, effects := [], «at» := t } F :=
          KeepsMerged.of_tasks hZ (forgetMember_tasks Z _ _)
        exact hForget.settleGroup (keeps_line_bound hForget hc ti) s.agentWaiters
      · rw [if_neg hr]
        have hres : res = Z := by
          unfold res Z
          simp only [afterMemberReport_eq, hsettle, hr, Bool.false_eq_true, ↓reduceIte]
        rw [hres]
        exact keeps_groupRelease hc hi ps Z hZ (by rw [hget, hU.state]; exact hrun)
          (by rw [hget, hU.line, hline]) (by rw [hget, hU.at_, hat])
          (fun q hq => hplaces q (List.mem_cons_of_mem _ hq))
    · exact keeps_groupRelease hc hi ps X h hrun hline hat (fun q hq => hplaces q (List.mem_cons_of_mem _ hq))

private theorem keeps_groupPR {s : State} {t : Core.Time} {ti : Nat} {tell : Bool} {X : Stepping}
    (hc : Rows.Contract s) (h : KeepsMerged { s, effects := [], «at» := t } X) (hi : ti < s.tasks.length)
    (hRun : (X.s.tasks.getD ti default).state = TaskRunning) (hg : grouped (X.s.tasks.getD ti default) = true) :
    KeepsMerged { s, effects := [], «at» := t } (releaseGroupImplementation X ti tell s.agentWaiters) := by
  let T := X.s.tasks.getD ti default
  change KeepsMerged { s, effects := [], «at» := t }
    (if T.wait == "" then releaseGroupMembers T ti tell s.agentWaiters (groupOf T) X else settleGroup X ti s.agentWaiters)
  by_cases hw : (T.wait == "") = true
  · rw [ite_eq_left hw]
    exact keeps_groupRelease hc hi _ X h hRun rfl rfl
      (fun _ hp => mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hp)
  · rw [ite_eq_right hw]
    exact h.settleGroup (keeps_line_bound h hc ti) s.agentWaiters

/-- An own pull request event moves only a running task at its implementation step. It ends a hold as a refusal
only when the task is not on main, and otherwise ends the hold as work on main. -/
theorem mout_pullRequestEvent (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : Rows.Contract s) :
    MOut s (pullRequestEvent s t p) := by
  have hN := hc.1
  have hB : KeepsMerged { s, effects := [], «at» := t }
      { s := { s with pullRequest := p.pullRequest }, effects := [], «at» := t } :=
    KeepsMerged.mk (KeepsMerged.refl _ hN) rfl
  unfold pullRequestEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind, id_pure, id_run, Stepping.out]
  by_cases hg : groupEvent s p = true
  · rw [ite_eq_left hg]
    by_cases hl : (!s.lingers) = true
    · rw [ite_eq_left hl]
      simp only [groupEvent, Bool.and_eq_true, beq_iff_eq] at hg
      obtain ⟨⟨⟨hf, -⟩, hr⟩, hgr⟩ := hg
      exact mout_keeps (keeps_groupPR (tell := p.tells) hc hB (C5Frames.taskIndex_found hf).1 hr hgr)
    · rw [ite_eq_right hl]
      exact mout_keeps hB
  rw [if_neg hg]
  unfold Workflow.releaseImplementation
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind, id_pure, id_run, Stepping.out]
  repeat' split
  all_goals first
    | exact mout_same hN []
    | exact mout_state hN _ _ rfl
    | (refine mout_keeps (t := t) ?_
       repeat' km_step)
  all_goals
    try
      have hrun : (s.tasks.getD (taskIndex s.tasks p.task).1 default).state = TaskRunning := by
        simpa only [bne_iff_ne, not_not] using
          (show ¬ ((s.tasks.getD (taskIndex s.tasks p.task).1 default).state != TaskRunning) = true from ‹_›)
      have hguard : ¬ (onMain (s.tasks.getD (taskIndex s.tasks p.task).1 default) &&
          stepsPassed (s.tasks.getD (taskIndex s.tasks p.task).1 default)) = true := by
        simp only [stepsPassed_running hrun, Bool.and_false, Bool.false_eq_true, not_false_eq_true]
  all_goals first
    | exact (pr_facts hc ‹_› ‹_›).1
    | exact (pr_facts hc ‹_› ‹_›).2.1
    | exact (pr_facts hc ‹_› ‹_›).2.2.1
    | exact (pr_facts hc ‹_› ‹_›).2.2.2
    | exact onMain_false_of_guard ‹_›

private theorem placed_role_index (role : String) :
    ∀ (xs : List LineStep) (base : Int64) (p : LineStep × Int64),
      (CaseRules.placed xs base).find? (fun q => q.1.role == role) = some p →
      ∃ j, xs[j]? = some p.1 ∧ p.2 = base + Int64.ofNat j ∧ p.1.role = role
  | [], _, _, h => by simp [CaseRules.placed] at h
  | x :: xs, base, p, h => by
    by_cases hx : x.role = role
    · have he : (x, base) = p := by simpa [CaseRules.placed, List.find?_cons, hx] using h
      rw [← he]
      exact ⟨0, rfl, by simp, hx⟩
    · have he : (CaseRules.placed xs (base + 1)).find? (fun q => q.1.role == role) = some p := by
        simpa [CaseRules.placed, List.find?_cons, hx] using h
      obtain ⟨j, hjs, hp, hr⟩ := placed_role_index role xs (base + 1) p he
      refine ⟨j + 1, hjs, ?_, hr⟩
      rw [hp, Int64.ofNat_add, Int64.add_assoc, Int64.add_comm (Int64.ofNat j) (Int64.ofNat 1)] <;> rfl

private theorem role_at_of_placed {T : Task} {r : Report} (hSmall : T.line.length < 2 ^ 62)
    (hStep : isStepPlace T T.«at» = true) (hPlace : rolePlace T r.role = T.«at») :
    (stepAt T T.«at»).1.role = r.role := by
  rw [CaseRules.rolePlace_rule] at hPlace
  rw [CaseRules.stepAt_rule]
  have hpos := (isStepPlace_toInt hStep).1
  by_cases hrole : ((CaseRules.stepOf T T.«at»).any fun w => w.role == r.role) = true
  · cases h : CaseRules.stepOf T T.«at» <;> simp [h] at hrole ⊢
    exact hrole
  · unfold CaseRules.rolePlaceOf CaseRules.places at hPlace
    simp only [hrole, Bool.false_eq_true, ↓reduceIte] at hPlace
    cases hfind : (CaseRules.placed T.line 1).find? (fun q => q.1.role == r.role) with
    | none =>
      simp only [hfind, Option.map_none, Option.getD_none] at hPlace
      rw [← hPlace, Int64.toInt_zero] at hpos
      omega
    | some q =>
      obtain ⟨j, hj, hq, hr⟩ := placed_role_index r.role T.line 1 q hfind
      simp only [hfind, Option.map_some, Option.getD_some] at hPlace
      have hj' : j < T.line.length := by
        by_cases hk : j < T.line.length
        · exact hk
        · rw [List.getElem?_eq_none (Nat.le_of_not_gt hk)] at hj
          contradiction
      have hAt : T.«at» = Int64.ofNat (j + 1) := by
        calc
          T.«at» = q.2 := hPlace.symm
          _ = 1 + Int64.ofNat j := hq
          _ = Int64.ofNat (j + 1) := by
            rw [Int64.ofNat_add, Int64.add_comm (Int64.ofNat j)] <;> rfl
      have hk : (T.«at» - 1).toNatClampNeg = j := by
        rw [hAt, Int64.ofNat_add, show Int64.ofNat 1 = 1 from rfl, Int64.add_sub_cancel, ← Int64.toNat_toInt,
          Int64.toInt_ofNat_of_lt (by omega)]
        simp
      have hb := isStepPlace_toInt hStep
      have hBounds : 1 ≤ T.«at» ∧ T.«at» ≤ Int64.ofNat T.line.length :=
        ⟨Int64.le_iff_toInt_le.mpr hb.1, Int64.le_iff_toInt_le.mpr hb.2⟩
      rw [CaseRules.stepOf, if_pos hBounds, hk, hj]
      exact hr

private theorem find_role_before {p : Int64 → Bool} :
    ∀ (xs : List Int64) (a b : Int64),
      List.Pairwise (fun u v => u.toInt ≤ v.toInt) xs →
      xs.find? p = some a → b ∈ xs → p b = true → a.toInt ≤ b.toInt
  | [], _, _, _, h, _, _ => by simp at h
  | x :: xs, a, b, hs, hf, hb, hp => by
    obtain ⟨hfirst, hsorted⟩ := List.pairwise_cons.mp hs
    by_cases h : p x = true
    · have ha : x = a := by simpa [List.find?_cons, h] using hf
      subst a
      rcases List.mem_cons.mp hb with rfl | hb
      · exact Int.le_refl _
      · exact hfirst b hb
    · have htail : xs.find? p = some a := by simpa [List.find?_cons, h] using hf
      rcases List.mem_cons.mp hb with rfl | hb
      · exact absurd hp h
      · exact find_role_before xs a b hsorted htail hb hp

private theorem groupMember_at_or_before {T : Task} {r : Report} {m : Int64}
    (hr : (stepAt T T.«at»).1.role = r.role) (hm : groupMember T r.role = m) (h0 : m ≠ 0) :
    m.toInt ≤ T.«at».toInt := by
  let p := fun q => (stepAt T q).1.role == r.role
  let l := if T.wait != "" then wholeGroupOf T else groupOf T
  have hfind : l.find? p = some m := by
    cases hx : l.find? p with
    | none =>
      change (l.find? p).getD 0 = m at hm
      rw [hx] at hm
      exact (h0 hm.symm).elim
    | some q =>
      have eq : q = m := by
        change (l.find? p).getD 0 = m at hm
        simpa only [hx, Option.getD_some] using hm
      exact congrArg some eq
  have hs : List.Pairwise (fun a b => a.toInt ≤ b.toInt) l := by
    unfold l
    split
    · exact (groupOf_pairwise (memberView T (groupStart T))).imp fun h => Int.le_of_lt h
    · exact (groupOf_pairwise T).imp fun h => Int.le_of_lt h
  have hmem : T.«at» ∈ l := by
    unfold l
    split
    · exact at_mem_wholeGroupOf T
    · obtain ⟨rest, hhead⟩ := groupOf_head T
      rw [hhead]; exact List.mem_cons_self
  exact find_role_before l m T.«at» hs hfind hmem (beq_iff_eq.mpr hr)

/-- R7's refusal in the copy: a current report it judges, which is not a late review, whose failure names only tasks on
main, is refused (the fixed `attestationOf`: `onMainFailure` on the names `attestationReport` settles on, LEGION
2026-12-17 22:48Z, narrowed to a report that is not late on 2026-12-18 17:14Z). -/
theorem report_refuses_main {s : State} {t : Core.Time} {r : Report} (hc : Rows.Contract s) (hJ : Workflow.Judged s r)
    (hC : Workflow.Current s r) (hl : Case.late s r = false) (hn : failureNames s r ≠ [])
    (hall : ∀ id ∈ failureNames s r, onMain (taskOf s.tasks id).1 = true) :
    Refusal s r (report s t r) := by
  have hA : s.attests = true ∧ isStepPlace (Case.task s r) (Case.task s r).«at» = true := by
    revert hn
    unfold failureNames
    cases s.attests <;> cases isStepPlace (Case.task s r) (Case.task s r).«at» <;> simp
  have hRL : RefusedLater s r := by
    refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ?_))))
    have fc : Case.current s r = true := hC
    have hg := hA
    have hthird : true = true ∧ s.attests = true ∧ isStepPlace (Case.task s r) (Case.task s r).«at» = true :=
      ⟨rfl, hg.1, hg.2⟩
    have hnames : failureNames s r =
        AttestRules.Names (attestedInputs s (Case.task s r) (Case.task s r).«at») (Case.row s r) r := by
      unfold failureNames
      simp only [hg.1, hg.2, Bool.not_true, Bool.or_self, Bool.false_eq_true, ↓reduceIte]
    have hall' : AttestRules.AllOnMain s
        (AttestRules.Names (attestedInputs s (Case.task s r) (Case.task s r).«at») (Case.row s r) r) := by
      rw [← hnames]; exact ⟨hn, hall⟩
    have hM : Case.late s r = false ∧ AttestRules.AllOnMain s
        (AttestRules.Names (attestedInputs s (Case.task s r) (Case.task s r).«at») (Case.row s r) r) := ⟨hl, hall'⟩
    show AttestRules.attestCode s (Case.task s r) (Case.row s r) (Case.entry s r) r (Case.current s r)
      (Case.late s r) ≠ ""
    unfold AttestRules.attestCode
    rw [fc]
    repeat' split
    all_goals first
      | decide
      | assumption
      | exact absurd hM ‹_›
      | exact absurd hall' ‹_›
      | exact absurd hthird ‹_›
      | simp_all
  have hPlaced : Case.placed s r = true := by
    cases hp : Case.placed s r
    · exact (hJ.2.2.2 ⟨beq_iff_eq.mp hC, hp⟩).elim
    · rfl
  have hpos : 1 ≤ (Case.task s r).«at» := Int64.le_iff_toInt_le.mpr (isStepPlace_toInt hA.2).1
  have hAt : Case.place s r = (Case.task s r).«at» := by
    rw [Case.placed, Case.place, CaseRules.reportPlaced_rule] at hPlaced
    have ha := of_decide_eq_true hPlaced
    rw [Case.place, CaseRules.rolePlace_rule]
    exact (ha.resolve_left (fun hn => hn ⟨rfl, hpos, rfl⟩)).1.2.2
  have taskAt (ti : Nat) (m : Int64) (hm : reportMember s r = (ti, m)) (h0 : m ≠ 0) :
      Case.task s r = s.tasks.getD ti default ∧ (stepAt (s.tasks.getD ti default)
        (s.tasks.getD ti default).«at»).1.role = r.role := by
    have hf := reportMember_found hm h0
    have hti := (C5Frames.taskIndex_found (show (taskIndex s.tasks (scopeTask s r)).2 = true by rw [hf])).1
    rw [hf] at hti
    have he : Case.task s r = s.tasks.getD ti default := by
      simp only [Case.task, Case.index, hf]
    have hSmall : (Case.task s r).line.length < 2 ^ 62 := by
      rw [he]
      exact hc.2.2 _ (Rows.getD_mem hti)
    exact ⟨he, by rw [← he]; exact role_at_of_placed hSmall hA.2 hAt⟩
  have rejectRaw : Refusal s r (reportOn { s, effects := [], «at» := t } r).out := by
    rcases reportOn_later (t := t) (g := none) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]; exact ⟨Or.inr rfl, _, rfl, rfl⟩
    · rw [hw]; exact ⟨Or.inl rfl, _, rfl, rfl⟩
  refine report_by_member (Refusal s r) (fun _ => rejectRaw) ?_ ?_
  · intro ti m hm h0 _
    obtain ⟨ht, hrole⟩ := taskAt ti m hm h0
    have hM := reportMember_place hm h0
    have hreview : lateMemberReview s (s.tasks.getD ti default) m r = false := by
      apply Bool.eq_false_iff.mpr
      intro h
      unfold lateMemberReview at h
      have hlower := of_decide_eq_true ((Bool.and_eq_true _ _).mp ((Bool.and_eq_true _ _).mp h).1).2
      have hUpper := groupMember_at_or_before hrole hM h0
      have he : m = (s.tasks.getD ti default).«at» :=
        Int64.toInt_inj.mp (Int.le_antisymm hUpper (Int64.le_iff_toInt_le.mp hlower))
      have hrd := ((Bool.and_eq_true _ _).mp h).2
      rw [he, ← ht] at hrd
      have hk : (Case.place s r == 0) = false := by
        rw [hAt]
        have hne : (Case.task s r).«at» ≠ 0 := by
          intro he
          rw [he] at hpos
          exact absurd hpos (by decide)
        simpa using hne
      let T := Case.task s r
      have hv : memberView T T.«at» = T := by cases T <;> rfl
      change lateReviewReport s (memberView T T.«at») (rowAt s.rows T.id T.«at» r.role)
        (entryRun s.runs T.id T.«at» r.role).1 r = true at hrd
      rw [hv] at hrd
      have hrow : Case.row s r = rowAt s.rows T.id T.«at» r.role := by
        unfold Case.row
        simp only [hk, Bool.false_and, Bool.false_eq_true, ↓reduceIte]
        rw [hAt]
      have hentry : Case.entry s r = (entryRun s.runs T.id T.«at» r.role).1 := by
        unfold Case.entry Case.entryOf
        simp only [hk, Bool.false_eq_true, ↓reduceIte]
        unfold Case.entryAt
        rw [hAt]
      change (Case.current s r && lateReviewReport s T (Case.row s r) (Case.entry s r) r) = false at hl
      rw [hC, Bool.true_and, hrow, hentry, hrd] at hl
      contradiction
    by_cases hL : C5Frames.LateRead s r
    · rw [lateMember_reportOn (st := { s, effects := [], «at» := t }) (r := r) hL]
      exact rejectRaw
    · have hg : (decide (r.returnTo < 0) || r.serving == 0 || r.serving != s.generation ||
          r.generation != s.generation) = false := by
        apply Bool.eq_false_iff.mpr
        intro h
        apply hL
        simpa only [C5Frames.LateRead, Bool.or_eq_true, decide_eq_true_eq, beq_iff_eq, bne_iff_ne, or_assoc] using h
      rw [lateMember_refuse hg (by rw [hM]; exact hreview)]
      exact ⟨Or.inl rfl, _, rfl, rfl⟩
  · intro ti m hm h0 hs
    obtain ⟨_, hrole⟩ := taskAt ti m hm h0
    have hle := groupMember_at_or_before hrole (reportMember_place hm h0) h0
    have hmem := (memberStanding_parts hs).2.2.2
    have he : m = (s.tasks.getD ti default).«at» :=
      Int64.toInt_inj.mp (Int.le_antisymm hle (at_toInt_le_of_mem_groupOf hmem))
    have hV : memberStart s t ti m = { s, effects := [], «at» := t, group := some { place := m } } := by
      unfold memberStart
      rw [he]
      have hv : memberView (s.tasks.getD ti default) (s.tasks.getD ti default).«at» = s.tasks.getD ti default := by
        cases s.tasks.getD ti default <;> rfl
      rw [hv]
      simp only [putTask, C5Frames.set_getD_self]
    rcases reportOn_later_fin (t := t) (g := some { place := m }) hJ hRL with
      ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [← hV] at hw
      rw [hw, afterMember_refuseSpent]
      exact ⟨Or.inr rfl, _, rfl, rfl⟩
    · rw [← hV] at hw
      rw [hw, afterMember_refuse]
      exact ⟨Or.inl rfl, _, rfl, rfl⟩

end MergedNeverBack

end Workflow
