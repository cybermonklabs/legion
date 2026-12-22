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

/-- One start pass keeps the walk: the old start loop of `agentAvailable`, pass by pass. Each start it makes is of a
task the reference does not hold on main and passed (`low_of_ready`). -/
theorem KeepsMerged.startPass {a x : Stepping} {g : Int64} {p : Option WorkPoint} (h : KeepsMerged a x) :
    KeepsMerged a (startPass x g p) := by
  unfold Workflow.startPass
  simp only [Id.run_bind, id_bind, id_pure, id_run]
  repeat' km_step
  all_goals exact MergedNeverBack.low_of_ready (by assumption) (MergedNeverBack.ready_of_guard (by assumption))

/-- The start passes (`startPasses`, LEGION 2026-12-19 11:23:24Z) keep the walk; `km_step` takes them by this lemma. -/
theorem KeepsMerged.startPasses {a x : Stepping} {g : Int64} {p : Option WorkPoint} {n : Nat}
    (h : KeepsMerged a x) : KeepsMerged a (startPasses g p n x) :=
  StartPasses.startPasses_induct (P := KeepsMerged a) g p (fun _ hy => KeepsMerged.startPass hy) n x h

/-! ## The events that start or hold a running task, end runs, or close owed tasks -/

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
         repeat' km_step)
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

/-- The report's task runs at a step of its line: what a move of it needs (`KeepsMerged.moveOn`). -/
def Moves (s : State) (r : Report) : Prop :=
  (Case.task s r).state = TaskRunning ∧ (stepAt (Case.task s r) (Case.task s r).«at»).2 = true

/-- `C5Reach.ReachAt` with what each move needs: the task runs at a step of its line, and a return names a task not on
main. Since S3 a report of a stale step that runs again at the merge passes it (`rerunPassed`) or, on work not on main,
clears the task's reruns and returns it (`rerunReturn`); a reviewer's round settles once the completion has cleared the
task's round obligation (`clearRound`, INFRA-6532 spec R7 revised 2026-12-19; since c2101c3a its stepping, `.2`, beside
the episode it answers) and ends with the end of its obligation (`endRound`, 4acf7572). -/
inductive MReach (s : State) (t : Core.Time) (r : Report) : Stepping → Prop
  | pre {st : Stepping} : C5Reach.Pre s t r st → MReach s t r st
  | moveOn {st : Stepping} (c : Handoff) (n : Notice) (w : StepRecord) : Moves s r → C5Reach.Pre s t r st →
      MReach s t r (moveOn st (Case.index s r) c n w)
  | returnWork {st : Stepping} (c : Handoff) (reason : String) (n : Notice) (w : StepRecord) : Moves s r →
      onMain (Case.task s r) = false → C5Reach.Pre s t r st →
      MReach s t r (returnWork st (Case.index s r) r.returnTo c reason n w)
  | settleRound {st : Stepping} (row : Row) (by_ : String) (at' : Core.Time) (c : Handoff) (n : Notice)
      (w : StepRecord) : Moves s r → C5Reach.Pre s t r st →
      MReach s t r (settleRound (clearRound st (Case.index s r)).2 (Case.index s r) row by_ at' c n w)
  | rerunPassed {st : Stepping} (place : Int64) (w : StepRecord) : Moves s r → C5Reach.Pre s t r st →
      MReach s t r (rerunPassed st (Case.index s r) place w)
  | rerunReturn {st : Stepping} (c : Handoff) (reason : String) (n : Notice) (w : StepRecord) :
      onMain (Case.task s r) = false → C5Reach.Pre s t r st →
      MReach s t r (returnWork (clearReruns st (Case.index s r)) (Case.index s r) r.returnTo c reason n w)
  | endRound {st : Stepping} : MReach s t r st → MReach s t r (endRound st (Case.index s r))
  | plain {st : Stepping} (f : Effect) : Quiet f → MReach s t r st → MReach s t r (emit st f).2
  | ite {a b : Stepping} {p : Prop} [Decidable p] : MReach s t r a → MReach s t r b →
      MReach s t r (if p then a else b)

/-- The output of a taken report: an `MReach` stepping, after the attestations settle, and, where the completion
answered a round episode, that episode's `answered` close as the last effect (Go `core/workflow/step.go:293-299` at
c2101c3a; `ProofsBase.Finishes`). Old form, before c2101c3a: the first disjunct alone; c2101c3a makes it false at the
reviewer's completion of a task that held a round episode (`Faults/RoundCloseRouted.lean`). -/
def MFinishes (s : State) (t : Core.Time) (r : Report) (out : State × List Effect) : Prop :=
  ∃ st, MReach s t r st ∧
    (out = ((settleAttestations st).s, (settleAttestations st).effects) ∨
      ∃ f, (f.kind = EffectClose ∧ f.close.kind = ObligationRound ∧
          f.close.subject = roundSubject s.issue (Case.task s r).id ∧ f.close.outcome = Core.Answered ∧
          f.close.episode ≠ 0) ∧
        out = ((emit (settleAttestations st) f).2.s, (emit (settleAttestations st) f).2.effects))

theorem mfinishes_ite {s : State} {t : Core.Time} {r : Report} {p : Prop} [Decidable p]
    {a b : Id (State × List Effect)} (ha : p → MFinishes s t r a.run) (hb : ¬ p → MFinishes s t r b.run) :
    MFinishes s t r (if p then a else b).run := by
  split
  · exact ha ‹_›
  · exact hb ‹_›

theorem mfinishes_settle {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : MReach s t r st) :
    MFinishes s t r (pure (report.settleStep st) : Id (State × List Effect)).run := ⟨st, h, Or.inl rfl⟩

theorem mfinishes_settle' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : MReach s t r st) :
    MFinishes s t r (report.settleStep st) := ⟨st, h, Or.inl rfl⟩

/-- `report`'s tail since c2101c3a where its completion answered no round episode: the settle, inlined
(`ProofsBase.finishes_settled`). -/
theorem mfinishes_settled {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : MReach s t r st) :
    MFinishes s t r
      (pure ((settleAttestations st).s, (settleAttestations st).effects) : Id (State × List Effect)).run :=
  ⟨st, h, Or.inl rfl⟩

/-- `report`'s tail since c2101c3a (Go `core/workflow/step.go:293-299`): the settle, then, where the episode it
answered is not 0 (`p`), that episode's `answered` close `f` (`ProofsBase.finishes_answered`). -/
theorem mfinishes_answered {s : State} {t : Core.Time} {r : Report} {st : Stepping} {p : Prop} [Decidable p]
    {f : Effect}
    (hf : p → f.kind = EffectClose ∧ f.close.kind = ObligationRound ∧
      f.close.subject = roundSubject s.issue (Case.task s r).id ∧ f.close.outcome = Core.Answered ∧
      f.close.episode ≠ 0)
    (h : MReach s t r st) :
    MFinishes s t r
      (pure ((if p then (emit (settleAttestations st) f).2 else settleAttestations st).s,
        (if p then (emit (settleAttestations st) f).2 else settleAttestations st).effects) :
        Id (State × List Effect)).run := by
  refine ⟨st, h, ?_⟩
  by_cases hp : p
  · refine Or.inr ⟨f, hf hp, ?_⟩
    show ((if p then (emit (settleAttestations st) f).2 else settleAttestations st).s,
      (if p then (emit (settleAttestations st) f).2 else settleAttestations st).effects) = _
    rw [if_pos hp]
  · refine Or.inl ?_
    show ((if p then (emit (settleAttestations st) f).2 else settleAttestations st).s,
      (if p then (emit (settleAttestations st) f).2 else settleAttestations st).effects) = _
    rw [if_neg hp]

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
    | some ``Workflow.returnWork, false =>
      if (x.getArg! 0).isAppOf ``Workflow.clearReruns then `(tactic| apply MReach.rerunReturn)
      else `(tactic| apply MReach.returnWork)
    | some ``Workflow.settleRound, false => `(tactic| apply MReach.settleRound)
    | some ``Workflow.rerunPassed, false => `(tactic| apply MReach.rerunPassed)
    | some ``Workflow.endRound, false => `(tactic| apply MReach.endRound)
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

/-- A rerun's report (S3): its task runs at its merge, a step of its line. -/
theorem moves_of_rerun {s : State} {r : Report} (h : Case.rerun s r = true) : Moves s r := by
  simp only [Case.rerun, Bool.and_eq_true, beq_iff_eq] at h
  exact ⟨h.1.1.1.1.2, stepAt_ok_of_standing h.1.1.1.1.1 (by decide) (by decide) (by decide) (by decide) (by decide)⟩

/-- The fail of a rerun the fixed copy returns (S3): its task is not on main (LEGION 2026-12-18 15:32Z (b): on work on
main the run passes). -/
theorem notMerged_of_rerun {s : State} {r : Report} (h1 : ¬ (Case.rerun s r && onMain (Case.task s r)) = true)
    (h2 : Case.rerun s r = true) : onMain (Case.task s r) = false := by
  rw [h2, Bool.true_and] at h1
  exact Bool.eq_false_iff.mpr h1

/-- The phase a report moves at (S3: a rerun's step's phase, else the phase its task stands at), off a rerun: the task's
own phase. -/
theorem stand_of_phase {s : State} {r : Report} {X p : Phase} (hn : ¬ Case.rerun s r = true)
    (h : ((if Case.rerun s r = true then X else standing (Case.task s r)) == p) = true) :
    (standing (Case.task s r) == p) = true := by
  rw [ite_eq_right hn] at h; exact h

theorem stands_of_phase {s : State} {r : Report} {X p q : Phase} (hn : ¬ Case.rerun s r = true)
    (h : ((if Case.rerun s r = true then X else standing (Case.task s r)) == p ||
      (if Case.rerun s r = true then X else standing (Case.task s r)) == q) = true) :
    (standing (Case.task s r) == p || standing (Case.task s r) == q) = true := by
  rw [ite_eq_right hn] at h; exact h

/-- A reviewer's completion that settles the round: its task runs at a step of its line, at its review or at its review
step's rerun at its merge. -/
theorem moves_of_review {s : State} {r : Report} (hg : ((Case.task s r).state == TaskPassed) = false) {X : Phase}
    (h : ((if Case.rerun s r = true then X else standing (Case.task s r)) == Reviewing) = true) : Moves s r := by
  by_cases hr : Case.rerun s r = true
  · exact moves_of_rerun hr
  · exact moves_of_one hg (stand_of_phase hr h) (by decide)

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

set_option maxHeartbeats 4000000 in
/-- A taken report of the task's current run: an `MReach` stepping, settled. -/
theorem report_mfinishes_current {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : Current s r) :
    MFinishes s t r (report s t r) := by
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
    Bool.not_true, Bool.true_and, Bool.false_and, f0, g1, g2, g3, fc, l1, l3, l4, l5, l6, l7, l8, fwk,
    C5Reach.returnWork_ite]
  repeat' (first | (intro _) | with_reducible apply mfinishes_ite)
  -- Since c2101c3a the tail settles, then closes the round episode the completion answered, if any
  -- (`mfinishes_settled`, `mfinishes_answered`).
  all_goals first
    | with_reducible apply mfinishes_settle
    | with_reducible apply mfinishes_settle'
    | with_reducible apply mfinishes_settled
    | (with_reducible apply mfinishes_answered
       case hf => exact fun hp => ⟨rfl, rfl, rfl, rfl, bne_iff_ne.mp hp⟩)
  all_goals repeat' mreach_step
  all_goals first
    | (apply C5Reach.Pre.base'; rfl)
    | exact moves_of_rerun ‹_›
    | exact moves_of_rerun (C5Reach.rerun_of_and ‹_›)
    | exact moves_of_one g3 (stand_of_phase ‹_› ‹_›) (by decide)
    | exact moves_of_two g3 (stands_of_phase ‹_› ‹_›) (by decide) (by decide)
    | exact moves_of_review g3 ‹_›
    | exact notMerged_of_rerun ‹_› ‹_›
    | exact notMerged_of_fail hR fc (stands_of_phase ‹_› ‹_›) ‹_›

set_option maxHeartbeats 1000000 in
/-- A taken report that is not of the task's current run: rule 17's writes alone, settled. -/
theorem report_mfinishes_left {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : ¬ Current s r) :
    MFinishes s t r (report s t r) := by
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
  repeat' (first | (intro _) | with_reducible apply mfinishes_ite)
  all_goals first
    | with_reducible apply mfinishes_settle
    | with_reducible apply mfinishes_settle'
    | with_reducible apply mfinishes_settled
    | (with_reducible apply mfinishes_answered
       case hf => exact fun hp => ⟨rfl, rfl, rfl, rfl, bne_iff_ne.mp hp⟩)
  all_goals repeat' mreach_step
  all_goals (apply C5Reach.Pre.base'; rfl)

theorem report_mfinishes {s : State} {t : Core.Time} {r : Report} (h : Taken s r) : MFinishes s t r (report s t r) := by
  by_cases hC : Current s r
  · exact report_mfinishes_current h hC
  · exact report_mfinishes_left h hC

/-- Rule 17's writes keep every task's place, line, state and merge: the walk holds of them. -/
theorem pre_keeps {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hN : (s.tasks.map (·.id)).Nodup)
    (h : C5Reach.Pre s t r st) : KeepsMerged { s, effects := [], «at» := t } st := by
  induction h with
  | base row h =>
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

/-- The completion's clear of the round obligation (`clearRound`, since c2101c3a its stepping, `.2`) writes only the
task's `round`: the task a move reads keeps its place and line. Where the task held no episode the stepping is
unchanged, and its task already has `round` 0. -/
theorem clearRound_getD_self {st : Stepping} {i : Nat} (hi : i < st.s.tasks.length) :
    (clearRound st i).2.s.tasks.getD i default = { st.s.tasks.getD i default with round := 0 } := by
  rw [clearRound_snd]
  split
  · rename_i h0
    have h0' : (st.s.tasks.getD i default).round = 0 := by simpa using h0
    generalize st.s.tasks.getD i default = T at h0' ⊢
    cases T
    try dsimp only at h0'
    subst h0'
    rfl
  · show (putTask st.s.tasks i _).getD i default = _
    unfold putTask
    simp [List.getD_eq_getElem?_getD, hi]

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
  | settleRound row by_ at' c n w hm hp =>
    rename_i X
    obtain ⟨hti, hl, hok, hN⟩ := move_facts hc hO hm hp
    have hC := KeepsMerged.clearRound (ti := Case.index s r) (pre_keeps hc.1 hp)
    have hti' : Case.index s r < (clearRound X (Case.index s r)).2.s.tasks.length := by
      rw [clearRound_snd]
      split
      · exact hti
      · simp only [putTask, List.length_set]; exact hti
    have hg := clearRound_getD_self hti
    exact KeepsMerged.settleRound hC hti' hl (by rw [hg]; exact hok) (by rw [hg]; exact hN)
  | rerunPassed place w hm hp =>
    obtain ⟨-, hl, -, -⟩ := move_facts hc hO hm hp
    exact KeepsMerged.rerunPassed (pre_keeps hc.1 hp) hl
  | rerunReturn c reason n w hnm hp =>
    have hk := pre_keeps hc.1 hp
    have hC := KeepsMerged.clearReruns (ti := Case.index s r) hk
    refine KeepsMerged.returnWork hC (KeepsMerged.lt (KeepsMerged.refl _ hc.1) hC (C5Frames.taskIndex_found hO).1)
      (Bool.eq_false_iff.2 fun e => ?_)
    have := onMain_follows (hC.task _).1 e
    exact absurd (this.symm.trans hnm) (by decide)
  | endRound _ ih => exact KeepsMerged.endRound ih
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

/-- Every report, from a state whose tasks meet the rows' contract. -/
theorem mout_report (s : State) (t : Core.Time) (r : Report) (hc : Rows.Contract s) : MOut s (report s t r) := by
  have hN := hc.1
  have hk : KeepsMerged { s, effects := [], «at» := t } { s, effects := [], «at» := t } := KeepsMerged.refl _ hN
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]; exact mout_refuse hk
  · rw [report_noRun h]
    obtain ⟨code, w, h1⟩ :=
      servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [h1]; exact mout_refuse hk
  · obtain ⟨w, hw⟩ := report_stale (t := t) h; rw [hw]; exact mout_refuseSpent hk
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h; rw [hw]; exact mout_refuseSpent hk
  · obtain ⟨w, hw⟩ := report_author (t := t) h; rw [hw]; exact mout_refuse hk
  · obtain ⟨w, hw⟩ := report_superseded (t := t) h; rw [hw]; exact mout_refuse hk
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h; rw [hw]; exact mout_refuse hk
  · obtain ⟨w, hw⟩ := report_behind (t := t) h; rw [hw]
    exact mout_refuse (km_ite (km_ite (KeepsMerged.emit hk) (KeepsMerged.owe hk)) hk)
  · obtain ⟨w, hw⟩ := report_stalePlace (t := t) h; rw [hw]; exact mout_refuse hk
  · rcases report_later (t := t) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]; exact mout_refuseSpent hk
    · rw [hw]; exact mout_refuse hk
  · -- Since c2101c3a a taken report's output may end with the `answered` close of the round episode it cleared
    -- (`MFinishes`' second case), an effect that writes no task.
    obtain ⟨st, hR, hout⟩ := report_mfinishes (t := t) h
    obtain ⟨r', hr, hk⟩ := KeepsMerged.settleAttestations (mreach_keeps hc (OfTask.bools h.1.1.1).2.1 hR) hc.2.2
    rcases hout with hout | ⟨f, -, hout⟩ <;> rw [hout]
    · exact mout_keepsR hr hk
    · exact mout_keepsR hr (KeepsMerged.emit hk)

/-- A `Settle`, from a state whose tasks meet the rows' contract: the held verifying waits are given back where nothing
verifies, the attestations settle, the runs over end, each retro held for children is released or held again, the
carried joins are asked, and the last pass returns. -/
theorem mout_settle (s : State) (at_ : Core.Time) (hc : Rows.Contract s) : MOut s (settle s at_) := by
  unfold settle
  obtain ⟨r, hr, hk⟩ := KeepsMerged.settleAttestations
    (KeepsMerged.releaseVerifying (KeepsMerged.refl { s, effects := [], «at» := at_ } hc.1)) hc.2.2
  exact mout_keepsR hr (KeepsMerged.returnLacking (Rows.oweCarriedReruns_induct _ (KeepsMerged.joinCarried
    (KeepsMerged.releaseHeldRetro (KeepsMerged.endOverRuns hk))) (fun _ _ _ hx => KeepsMerged.oweRerun hx)))

theorem low_of_passed_false {T : Task} (h : stepsPassed T = false) : onMain T = true → stepsPassed T = false :=
  fun _ => h

/-- The round's guard (`roundEvent`, LEGION 2026-12-17 22:52Z): a task it reaches is not on main and passed. -/
theorem low_of_merged_guard {T : Task} (h : ¬ (onMain T && stepsPassed T) = true) :
    onMain T = true → stepsPassed T = false := by
  intro hm; simpa [hm] using h

/-- The guard of a hold's end as a refusal (`pullRequestEvent`, LEGION 2026-12-18 20:12Z): the task is not on main. -/
theorem onMain_false_of_guard {T : Task} {b : Bool} (h : ¬ (onMain T || b) = true) : onMain T = false := by
  cases hm : onMain T
  · rfl
  · rw [hm] at h; exact absurd rfl h

/-- What a move of the task an own pull request's event names reads: it stands in the list at its implementation step,
so at a step of its line, and its steps have not passed, so the reference does not hold it on main and passed. -/
theorem pr_facts {s : State} (hc : Rows.Contract s) {id : String}
    (hf : ¬(!(taskIndex s.tasks id).snd) = true)
    (hs : ¬(standing (s.tasks.getD (taskIndex s.tasks id).fst default) != Implementing) = true)
    (hp : ¬ stepsPassed (s.tasks.getD (taskIndex s.tasks id).fst default) = true) :
    (taskIndex s.tasks id).1 < s.tasks.length ∧ Low s (taskIndex s.tasks id).1 ∧
      (stepAt (s.tasks.getD (taskIndex s.tasks id).1 default)
        (s.tasks.getD (taskIndex s.tasks id).1 default).«at»).2 = true ∧
      (s.tasks.getD (taskIndex s.tasks id).1 default).line.length < 2 ^ 62 := by
  have hf' : (taskIndex s.tasks id).snd = true := by simpa using hf
  have hs' : standing (s.tasks.getD (taskIndex s.tasks id).fst default) = Implementing := by simpa using hs
  have hp' : stepsPassed (s.tasks.getD (taskIndex s.tasks id).fst default) = false := by simpa using hp
  have hti := (C5Frames.taskIndex_found hf').1
  exact ⟨hti, low_of_passed_false hp',
    stepAt_ok_of_standing hs' (by decide) (by decide) (by decide) (by decide) (by decide),
    hc.2.2 _ (Rows.getD_mem hti)⟩

/-- An event of the task's own pull request, from a state whose tasks meet the rows' contract: it moves on only a task
that stands at its implementation step with its steps not passed (a passed task holds no completion, on main or not:
the review of cybermonklabs/legion#11055, F1 and D1); off implementing it tells the merger (`tellMerger`), which writes
no task; it ends a hold as a refusal only of a task not on main, and a hold of a task on main as work on main (LEGION
2026-12-18 20:12Z). -/
theorem mout_pullRequestEvent (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : Rows.Contract s) :
    MOut s (pullRequestEvent s t p) := by
  have hN := hc.1
  unfold pullRequestEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind]
  -- `split` on the expanded event exceeds `simp`'s steps with the stepping written out; name it first.
  generalize hst : ({ s := { s with pullRequest := gatePull s.pullRequest p }, effects := [], «at» := t } :
    Stepping) = st0
  repeat' split
  all_goals subst hst
  all_goals (try dsimp only)
  all_goals first
    | exact mout_same hN []
    | exact mout_state hN _ _ rfl
    | (refine mout_keeps (t := t) ?_
       repeat' km_step)
  all_goals first
    | exact (pr_facts hc ‹_› ‹_› ‹_›).1
    | exact (pr_facts hc ‹_› ‹_› ‹_›).2.1
    | exact (pr_facts hc ‹_› ‹_› ‹_›).2.2.1
    | exact (pr_facts hc ‹_› ‹_› ‹_›).2.2.2
    | exact onMain_false_of_guard ‹_›

/-- S3's widened `pull_request` event, from a state whose tasks meet the rows' contract: since c2101c3a the expiry of a
deferred merge-state read tells the owner of a stuck round only (`tellDeferredReviewExpired`, which writes no task);
nothing at a review or a fact only the round reads where no round stands or is held (`roundOnly`); at implementing the
gate's own event; elsewhere the review event or the change, then the round after it, which skips a passed task on main
(`roundEvent`'s guard, LEGION 2026-12-17 22:52Z), so the round reads the reference's `Low` of its task. -/
theorem mout_roundEvent (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : Rows.Contract s) :
    MOut s (roundEvent s t p) := by
  have hN := hc.1
  have hk : KeepsMerged { s, effects := [], «at» := t } { s, effects := [], «at» := t } := KeepsMerged.refl _ hN
  unfold roundEvent
  rcases hT : taskIndex s.tasks p.task with ⟨ti, found⟩
  have hfound : found = true → ti < s.tasks.length := fun hf => by
    have := (C5Frames.taskIndex_found (l := s.tasks) (id := p.task) (by rw [hT]; exact hf)).1
    rwa [hT] at this
  simp only [Id.run_pure, Id.run_bind]
  cases found
  · simp only [Bool.not_false, ↓reduceIte]
    exact mout_same hN []
  have hti := hfound rfl
  simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
  split
  · split
    · exact mout_keeps (t := t) (KeepsMerged.tellDeferredReviewExpired hk)
    · exact mout_same hN []
  split
  · exact mout_same hN []
  split
  · exact mout_pullRequestEvent s t p hc
  have hE : ∀ X : Stepping, KeepsMerged { s, effects := [], «at» := t } X → ∀ by_ : String,
      KeepsMerged { s, effects := [], «at» := t }
        (if (onMain (s.tasks.getD ti default) && stepsPassed (s.tasks.getD ti default)) = true then X
         else roundAfter X ti by_) := by
    intro X hX by_
    split
    · exact hX
    · exact KeepsMerged.roundAfter hX (KeepsMerged.lt hk hX hti) (low_of_merged_guard ‹_›) hc.2.2
  refine mout_keeps (t := t) (hE _ ?_ _)
  split
  · exact KeepsMerged.reviewOn hk
  · exact KeepsMerged.changeOn hk

/-- Go's `Step` at a `pull_request` event: the implementing gate's own event, or the widened one (S3). -/
theorem mout_pullRequestStep (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : Rows.Contract s) :
    MOut s (pullRequestStep s t p) := by
  unfold pullRequestStep
  split
  · exact mout_pullRequestEvent s t p hc
  · exact mout_roundEvent s t p hc

/-- R7's refusal in the copy: a current report it judges, which is not a late review, whose failure names only tasks on
main, is refused (the fixed `attestationOf`: `onMainFailure` on the names `attestationReport` settles on, LEGION
2026-12-17 22:48Z, narrowed to a report that is not late on 2026-12-18 17:14Z). -/
theorem report_refuses_main {s : State} {t : Core.Time} {r : Report} (hJ : Workflow.Judged s r)
    (hC : Workflow.Current s r) (hl : Case.late s r = false) (hn : failureNames s r ≠ [])
    (hall : ∀ id ∈ failureNames s r, onMain (taskOf s.tasks id).1 = true) :
    Refusal s r (report s t r) := by
  have hRL : RefusedLater s r := by
    refine Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ?_))))
    have fc : Case.current s r = true := hC
    have hg : s.attests = true ∧ isStepPlace (Case.task s r) (Case.task s r).«at» = true := by
      revert hn
      unfold failureNames
      cases s.attests <;> cases isStepPlace (Case.task s r) (Case.task s r).«at» <;> simp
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
  rcases report_later (t := t) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
  · rw [hw]; unfold Refusal; exact ⟨Or.inr rfl, _, rfl, rfl⟩
  · rw [hw]; unfold Refusal; exact ⟨Or.inl rfl, _, rfl, rfl⟩

end MergedNeverBack

end Workflow
