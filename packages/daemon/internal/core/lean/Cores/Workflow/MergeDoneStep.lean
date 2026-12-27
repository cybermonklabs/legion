import Cores.Workflow.MergeDoneWalk
import Cores.Workflow.MergedNeverBackStep
import Cores.Workflow.DoneKeptStep
import Cores.Workflow.SignOffRest

/-!
# 7a(2) over every step and every run: a task that merges is made verifying or done only once its work is on main

`merging_done_on_main`: every event of the copy's `step`, from every state whose tasks meet the rows' contract and the
loader's contract on tasks that merge (`DoneKept.MergeContract`), makes a task that merges verifying or done only where
its own work is on main (`DoneKept.MergingDoneOnMain`). Each event's output is a stepping the walk (`MergeDoneWalk.lean`)
reaches from the input (`MainOut`). A taken report reaches its move through `RReach`, which keeps the branch it takes and,
for a move on, that the report's task stands at a step of its line that is no merge. The settle of the attestations
moves only a task that waits for its attestation, which no task does at a merge. `run_merging_done_on_main` is 7a(2) at
each step of every run: a step keeps both contracts (`step_keeps_mergeContract`).
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open DoneOnly DoneKept MergedNeverBack

/-! ## The walk's last functions -/

theorem joinedOf_wait (u : Task) (r : Report) :
    (MergedNeverBack.joinedOf u r).wait = u.wait ∧
      (MergedNeverBack.joinedOf u r).passedHeadOnMain = u.passedHeadOnMain := by
  unfold MergedNeverBack.joinedOf
  refine forIn_inv (fun t : Task => t.wait = u.wait ∧ t.passedHeadOnMain = u.passedHeadOnMain) ⟨rfl, rfl⟩ ?_
  intro a _ b hb
  dsimp only
  split
  · exact hb
  · exact hb

theorem KeepsMain.keepAttestations {a x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation}
    (h : KeepsMain a x) : KeepsMain a (keepAttestations x ti r kept) := by
  have hK : KeepsMain a (MergedNeverBack.keepEvidence x kept) :=
    KeepsMain.mk h (MergedNeverBack.keepEvidence_tasks x kept)
  rw [MergedNeverBack.keepAttestations_eq]
  split
  · exact hK
  · obtain ⟨h1, h2, h3, -, h5, h6⟩ :=
      MergedNeverBack.joinedOf_kept ((MergedNeverBack.keepEvidence x kept).s.tasks.getD ti default) r
    have hsh : DoneOnly.shape
        (MergedNeverBack.joinedOf ((MergedNeverBack.keepEvidence x kept).s.tasks.getD ti default) r) =
        DoneOnly.shape ((MergedNeverBack.keepEvidence x kept).s.tasks.getD ti default) := by
      obtain ⟨e1, e2, e3⟩ := MergedNeverBack.shape_eq h1
      simp only [DoneOnly.shape, e1, e2, e3]
    have hhd : (MergedNeverBack.joinedOf ((MergedNeverBack.keepEvidence x kept).s.tasks.getD ti default) r).passedHead =
        ((MergedNeverBack.keepEvidence x kept).s.tasks.getD ti default).passedHead := by
      have h1' := h1
      simp only [MergedNeverBack.shape, Prod.mk.injEq] at h1'
      exact h1'.2.2.2.2
    exact KeepsMain.put hK rfl (TaskMain.congr (hK.task ti) hsh
      (onMainFacts_of_fields h2 h3 (joinedOf_wait _ r).2 hhd) h3 h6 (joinedOf_wait _ r).1 h5)

/-- One pass of the settle's loop: it leaves the stepping, rejoins a task, or moves on a task that waits for its
attestation at a step of its line, the sign-off's move marking the effects from the pass's own on (`acceptedMove`,
INFRA-6532 S4). -/
theorem settleBody_moves (settled : State) (t : Task) (st : Stepping) :
    ∃ y, MergedNeverBack.settleBody settled t st = ForInStep.yield y ∧
      (y = st ∨ (∃ c, y = rejoinAttester st (taskIndex st.s.tasks t.id).1 c) ∨
        t.wait = WaitAttestation ∧ (stepAt t t.«at»).2 = true ∧
          ∃ p c e w, y = acceptedMove p t st.effects.length (moveOn st (taskIndex st.s.tasks t.id).1 c e w)) := by
  unfold MergedNeverBack.settleBody
  simp only [Id.run_pure, Id.run_bind, bind, pure]
  repeat' split
  all_goals first
    | exact ⟨_, rfl, Or.inl rfl⟩
    | exact ⟨_, rfl, Or.inr (Or.inl ⟨_, rfl⟩)⟩
    | (refine ⟨_, rfl, Or.inr (Or.inr ⟨?_, ?_, _, _, _, _, rfl⟩)⟩ <;> simp_all)

/-- One pass of the settle of the attestations: it rejoins tasks, and moves on a task that waits for its attestation,
which no task does at a merge, so it stands at a step of its line that is no merge. -/
theorem KeepsMain.settlePass {a x : Stepping} (h : KeepsMain a x) : KeepsMain a (settlePass x) := by
  rw [MergedNeverBack.settlePass_eq]
  split
  · exact h
  have hF : KeepsMain a (Workflow.finishAttested x) := KeepsMain.finishAttested h
  generalize hS : Workflow.finishAttested x = S at hF ⊢
  have hNS : (S.s.tasks.map (·.id)).Nodup := hF.nodup
  let P : List Task → Stepping → Prop := fun done y =>
    KeepsMain a y ∧ ∀ u ∈ S.s.tasks, u.id ∉ done.map (·.id) →
      (y.s.tasks.getD (taskIndex y.s.tasks u.id).1 default).«at» = u.«at»
  have hP : P S.s.tasks (Id.run (forIn S.s.tasks S (MergedNeverBack.settleBody S.s))) := by
    refine Rows.forIn_prefix S.s.tasks S (MergedNeverBack.settleBody S.s) P ⟨hF, fun u hu _ => by
      rw [MergedNeverBack.getD_index_of_mem hNS hu]⟩ ?_
    intro done t rest y hl ⟨hy, hat⟩
    have ht : t ∈ S.s.tasks := by rw [hl]; simp
    have hnd : (done ++ t :: rest).map (·.id) |>.Nodup := by rw [← hl]; exact hNS
    have htd : t.id ∉ done.map (·.id) := by
      intro hm
      simp only [List.map_append, List.map_cons] at hnd
      exact (List.nodup_append.1 hnd).2.2 _ hm _ (List.mem_cons_self) rfl
    have hfound : t.id ∈ y.s.tasks.map (·.id) := by rw [hy.ids, ← hF.ids]; exact List.mem_map_of_mem ht
    obtain ⟨hti, hid⟩ := Rows.taskIndex_mem hfound
    have hSt : S.s.tasks.getD (taskIndex S.s.tasks t.id).1 default = t := MergedNeverBack.getD_index_of_mem hNS ht
    have hidx : (taskIndex y.s.tasks t.id).1 = (taskIndex a.s.tasks t.id).1 := by rw [hy.index]
    have hidxS : (taskIndex S.s.tasks t.id).1 = (taskIndex a.s.tasks t.id).1 := by rw [hF.index]
    have hother : ∀ y' : Stepping, SettleFrame.Frame (taskIndex y.s.tasks t.id).1 y y' →
        ∀ u ∈ S.s.tasks, u.id ∉ (done ++ [t]).map (·.id) →
          (y'.s.tasks.getD (taskIndex y'.s.tasks u.id).1 default).«at» = u.«at» := by
      intro y' hfr u hu hud
      have hud' : u.id ∉ done.map (·.id) := fun hm =>
        hud (by simp only [List.map_append]; exact List.mem_append_left _ hm)
      have hne : u.id ≠ t.id := fun he => hud (by simp [he])
      have hix : taskIndex y'.s.tasks u.id = taskIndex y.s.tasks u.id := SettleAttest.taskIndex_ids hfr.1.2.2.1 u.id
      rw [hix]
      have hfu : u.id ∈ y.s.tasks.map (·.id) := by rw [hy.ids, ← hF.ids]; exact List.mem_map_of_mem hu
      obtain ⟨hui, huid⟩ := Rows.taskIndex_mem hfu
      have hij : (taskIndex y.s.tasks u.id).1 ≠ (taskIndex y.s.tasks t.id).1 := by
        intro he; rw [he, hid] at huid; exact hne huid.symm
      rcases hfr.2 _ hij with e | ⟨-, e⟩ <;> rw [e] <;> exact hat u hu hud'
    obtain ⟨y', hb, hc⟩ := settleBody_moves S.s t y
    refine ⟨y', hb, ?_⟩
    rcases hc with rfl | ⟨b, rfl⟩ | ⟨hwt, hok, p, c, e, w, rfl⟩
    · exact ⟨hy, fun u hu hud =>
        hat u hu (fun hm => hud (by simp only [List.map_append]; exact List.mem_append_left _ hm))⟩
    · exact ⟨KeepsMain.rejoinAttester hy, hother _ (SettleFrame.rejoin_frame y _ b).1⟩
    · have hTt : TaskMain a.s (taskIndex S.s.tasks t.id).1 t := by
        have := hF.task (taskIndex S.s.tasks t.id).1
        rwa [hSt] at this
      have hph : (stepAt t t.«at»).1.phase ≠ Merging := hTt.2.2.2.2.1 (Or.inl hwt)
      have hat' : (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default).«at» = t.«at» := hat t ht htd
      have hline : (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default).line = t.line := by
        have h1 := (hy.task (taskIndex y.s.tasks t.id).1).1
        have h2 := hTt.1
        rw [hidxS, ← hidx] at h2
        exact (shape_eq (h1.trans h2.symm)).2.2
      have hstep : stepAt (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default)
          (y.s.tasks.getD (taskIndex y.s.tasks t.id).1 default).«at» = stepAt t t.«at» := by
        rw [hat', Rows.stepAt_congr hline]
      refine ⟨KeepsMain.acceptedMove (KeepsMain.moveOn hy (by rw [hstep]; exact hok) (by rw [hstep]; exact hph)), ?_⟩
      exact hother _
        (SettleFrame.Frame.acceptedMove (SettleFrame.moveOn_frame y _ c e w hti hy.nodup).1 (Nat.le_refl _) p t)
  exact hP.1

/-- The sign-off pass (`settleSignOffs`, INFRA-6532 S4): each task signed off moves on from its acceptance, a step of
its line that is no merge. -/
theorem KeepsMain.settleSignOffs {a x : Stepping} (h : KeepsMain a x) : KeepsMain a (settleSignOffs x) :=
  SignOffRest.settleSignOffs_signed (KeepsMain a)
    (fun b ti t hb _ _ hcur hs => by
      have hok := MergedNeverBack.ok_of_signedOff hs
      have hph := (SettleFrame.atAcceptance_of_signedOff hs).2.2
      exact KeepsMain.acceptedMove (KeepsMain.moveOn hb (by rw [hcur]; exact hok) (by rw [hcur, hph]; decide)))
    x h.nodup h

/-- The settle of the attestations: its round (the sign-off pass, then the attestation pass), again until a round is
quiet. -/
theorem KeepsMain.settleAttestations {a x : Stepping} (h : KeepsMain a x) : KeepsMain a (settleAttestations x) :=
  SettleRepeat.settle_inv_of (KeepsMain a) (fun _ hx => KeepsMain.settlePass hx)
    (fun _ hx => KeepsMain.settleSignOffs hx) x h

namespace DoneKept

/-! ## What the statement reads of a step's output -/

/-- A stepping the walk reached from the input. -/
def MainOut (s : State) (out : State × List Effect) : Prop := ∃ x : Stepping, out.1 = x.s ∧ KeepsMain (ref s) x

theorem mainOut_of {s : State} {t : Core.Time} {X : Stepping} (h : KeepsMain { s, effects := [], «at» := t } X) :
    MainOut s (X.s, X.effects) :=
  ⟨X, rfl, h⟩

theorem mainOut_same {s : State} (hc : Rows.Contract s) (hm : MergeContract s) (E : List Effect) :
    MainOut s (s, E) :=
  ⟨{ s, effects := E, «at» := 0 }, rfl, KeepsMain.refl_of (X := { s, effects := E, «at» := 0 }) hc hm⟩

/-- The statement, of an output the walk reached. -/
theorem mergingDoneOnMainAt_of {s : State} {out : State × List Effect} (h : MainOut s out) :
    MergingDoneOnMainAt s out := by
  intro T hT hm hd hU
  obtain ⟨x, hx, hk⟩ := h
  rw [hx] at hT
  obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem hT
  have hgi : x.s.tasks.getD i default = x.s.tasks[i] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
  have hlen : i < s.tasks.length := by
    have := hk.2.2.1
    simp only [ref] at this
    omega
  have hT' : TaskMain s i x.s.tasks[i] := by
    have := hk.task i
    rw [hgi] at this
    exact this
  rcases hT'.2.2.2.2.2 hm hd with h1 | h1
  · have hU' := hU (s.tasks.getD i default) (Rows.getD_mem hlen) (DoneOnly.shape_eq hT'.1).1.symm
    rw [hU'] at h1
    exact absurd h1 (by decide)
  · exact onMain_of_own h1

/-- The output's state meets the loader's contract on tasks that merge. -/
theorem mergeContract_of {s : State} {out : State × List Effect} (h : MainOut s out) : MergeContract out.1 := by
  obtain ⟨x, hx, hk⟩ := h
  rw [hx]
  have hline : ∀ u ∈ x.s.tasks, ∃ i, i < x.s.tasks.length ∧ u = x.s.tasks.getD i default := by
    intro u hu
    obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem hu
    exact ⟨i, hi, by rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]⟩
  refine ⟨fun u hu => ?_, fun u hu => ?_, fun u hu => ?_, fun u hu => ?_⟩
  · obtain ⟨i, hi, rfl⟩ := hline u hu
    exact (hk.line hi).1
  · obtain ⟨i, hi, rfl⟩ := hline u hu
    exact (hk.line hi).2.1
  · obtain ⟨i, hi, rfl⟩ := hline u hu
    exact (hk.task i).2.2.2.1
  · obtain ⟨i, hi, rfl⟩ := hline u hu
    exact fun hp => ⟨fun hw => (hk.task i).2.2.2.2.1 (Or.inl hw) hp, fun hw => (hk.task i).2.2.2.2.1 (Or.inr hw) hp⟩

/-! ## A taken report: rule 17's writes, then at most one move of its own task, at a step of its line that is no
merge -/

/-- The report's task stands at a step of its line that is no merge. -/
def StepMoves (s : State) (r : Report) : Prop :=
  (stepAt (Case.task s r) (Case.task s r).«at»).2 = true ∧
    (stepAt (Case.task s r) (Case.task s r).«at»).1.phase ≠ Merging

/-- `C5Reach.ReachAt`, with what each move needs: the report's task stands at a step of its line that is no merge. Since
S3 a reviewer's round settles once the completion has cleared the task's round obligation (`clearRound`, INFRA-6532
spec R7 revised 2026-12-19), and moves the task on only where it stands at its review step (`KeepsMain.settleRound`); a
report of a stale step that runs again at the merge passes it (`rerunPassed`) or clears the task's reruns and returns it
(`rerunReturn`); the round ends with the end of its obligation (`endRound`, 4acf7572). -/
inductive RReach (s : State) (t : Core.Time) (r : Report) : Stepping → Prop
  | pre {st : Stepping} : C5Reach.Pre s t r st → RReach s t r st
  | moveOn {st : Stepping} (c : Handoff) (n : Notice) (w : StepRecord) : StepMoves s r → C5Reach.Pre s t r st →
      RReach s t r (moveOn st (Case.index s r) c n w)
  | returnWork {st : Stepping} (c : Handoff) (reason : String) (n : Notice) (w : StepRecord) :
      C5Reach.Pre s t r st → RReach s t r (returnWork st (Case.index s r) r.returnTo c reason n w)
  | settleRound {st : Stepping} (row : Row) (by_ : String) (at' : Core.Time) (c : Handoff) (n : Notice)
      (w : StepRecord) : C5Reach.Pre s t r st →
      RReach s t r (settleRound (clearRound st (Case.index s r)) (Case.index s r) row by_ at' c n w)
  | rerunPassed {st : Stepping} (place : Int64) (w : StepRecord) : C5Reach.Pre s t r st →
      RReach s t r (rerunPassed st (Case.index s r) place w)
  | rerunReturn {st : Stepping} (c : Handoff) (reason : String) (n : Notice) (w : StepRecord) :
      C5Reach.Pre s t r st →
      RReach s t r (returnWork (clearReruns st (Case.index s r)) (Case.index s r) r.returnTo c reason n w)
  | endRound {st : Stepping} : RReach s t r st → RReach s t r (endRound st (Case.index s r))
  | plain {st : Stepping} (f : Effect) : Quiet f → RReach s t r st → RReach s t r (emit st f).2
  | ite {a b : Stepping} {p : Prop} [Decidable p] : RReach s t r a → RReach s t r b →
      RReach s t r (if p then a else b)

/-- The output of a taken report: an `RReach` stepping, after the attestations settle. -/
def RFinishes (s : State) (t : Core.Time) (r : Report) (out : State × List Effect) : Prop :=
  ∃ st, RReach s t r st ∧ out = ((settleAttestations st).s, (settleAttestations st).effects)

theorem rfinishes_ite {s : State} {t : Core.Time} {r : Report} {p : Prop} [Decidable p]
    {a b : Id (State × List Effect)} (ha : p → RFinishes s t r a.run) (hb : ¬ p → RFinishes s t r b.run) :
    RFinishes s t r (if p then a else b).run := by
  split
  · exact ha ‹_›
  · exact hb ‹_›

theorem rfinishes_settle {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : RReach s t r st) :
    RFinishes s t r (pure (report.settleStep st) : Id (State × List Effect)).run := ⟨st, h, rfl⟩

theorem rfinishes_settle' {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : RReach s t r st) :
    RFinishes s t r (report.settleStep st) := ⟨st, h, rfl⟩

theorem RReach.plain' {s : State} {t : Core.Time} {r : Report} {st : Stepping} {f : Effect}
    (h : RReach s t r st) (hq : Quiet f) : RReach s t r (emit st f).2 := RReach.plain f hq h

theorem rreach_ite {s : State} {t : Core.Time} {r : Report} {a b : Stepping} {p : Prop} [Decidable p]
    (ha : p → RReach s t r a) (hb : ¬ p → RReach s t r b) : RReach s t r (if p then a else b) := by
  split
  · exact ha ‹_›
  · exact hb ‹_›

open Lean Elab Tactic Meta in
/-- One step of `RReach` or `C5Reach.Pre` by the head of the stepping the goal names: `mreach_step`
(`MergedNeverBackReport.lean`) for `RReach`. -/
elab "rreach_step" : tactic => do
  let tgt ← instantiateMVars (← getMainTarget)
  let pre := tgt.getAppFn.constName? == some ``Workflow.C5Reach.Pre
  unless pre || tgt.getAppFn.constName? == some ``Workflow.DoneKept.RReach do
    throwError "rreach_step: no step for {tgt}"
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
    else `(tactic| refine RReach.plain' (f := $f) ?_ (Workflow.quiet_of rfl))
  let ctor ← (match n, pre with
    | some ``ite, true => `(tactic| apply C5Reach.Pre.ite)
    | some ``ite, false => `(tactic| refine rreach_ite (fun _ => ?_) (fun _ => ?_))
    | some ``Prod.snd, _ => plainStep
    | some ``Workflow.moveOn, false => `(tactic| apply RReach.moveOn)
    | some ``Workflow.returnWork, false =>
      if (x.getArg! 0).isAppOf ``Workflow.clearReruns then `(tactic| apply RReach.rerunReturn)
      else `(tactic| apply RReach.returnWork)
    | some ``Workflow.settleRound, false => `(tactic| apply RReach.settleRound)
    | some ``Workflow.rerunPassed, false => `(tactic| apply RReach.rerunPassed)
    | some ``Workflow.endRound, false => `(tactic| apply RReach.endRound)
    | _, false => `(tactic| apply RReach.pre)
    | some ``Workflow.tellLateReview, true => `(tactic| apply C5Reach.Pre.lateReview)
    | some ``Workflow.tellPullRequestAtAnotherHead, true => `(tactic| apply C5Reach.Pre.pullRequest)
    | some ``Workflow.keepAttestations, true => `(tactic| apply C5Reach.Pre.keep)
    | some ``Workflow.mergerCompleted, true => `(tactic| apply C5Reach.Pre.merger)
    | some ``Workflow.Stepping.mk, true => `(tactic| apply C5Reach.Pre.rows)
    | _, true => throwError "rreach_step: no constructor for {x.getAppFn}" : TacticM (TSyntax `tactic))
  evalTactic ctor

/-- A task that stands at the phase of a step stands at a step of that phase. -/
theorem phase_of_standing {T : Task} {p : Phase} (h : standing T = p) (hp : StepPhaseOf p) :
    (stepAt T T.«at»).1.phase = p := by
  have hX : p ≠ Admitted ∧ p ≠ Held ∧ p ≠ AwaitingChildren ∧ p ≠ Verifying ∧ p ≠ Done := by
    rcases hp with rfl | rfl | rfl | rfl | rfl | rfl <;> decide
  unfold standing at h
  split at h
  · rcases hs : stepAt T T.«at» with ⟨step, ok⟩
    rw [hs] at h
    cases ok
    · exact absurd h.symm hX.1
    · exact h
  · split at h
    · exact absurd h.symm hX.2.1
    · split at h
      · exact absurd h.symm hX.2.2.1
      · split at h
        · exact absurd h.symm hX.2.2.2.1
        · exact absurd h.symm hX.2.2.2.2

theorem stepMoves_of_one {s : State} {r : Report} {p : Phase} (h : (standing (Case.task s r) == p) = true)
    (hp : StepPhaseOf p) : StepMoves s r := by
  have e : standing (Case.task s r) = p := by simpa using h
  have hX : p ≠ Admitted ∧ p ≠ Held ∧ p ≠ AwaitingChildren ∧ p ≠ Verifying ∧ p ≠ Done ∧ p ≠ Merging := by
    rcases hp with rfl | rfl | rfl | rfl | rfl | rfl <;> decide
  refine ⟨MergedNeverBack.stepAt_ok_of_standing e hX.1 hX.2.1 hX.2.2.1 hX.2.2.2.1 hX.2.2.2.2.1, ?_⟩
  rw [phase_of_standing e hp]
  exact hX.2.2.2.2.2

theorem stepMoves_of_two {s : State} {r : Report} {p q : Phase}
    (h : (standing (Case.task s r) == p || standing (Case.task s r) == q) = true) (hp : StepPhaseOf p)
    (hq : StepPhaseOf q) : StepMoves s r := by
  simp only [Bool.or_eq_true] at h
  rcases h with h | h
  · exact stepMoves_of_one h hp
  · exact stepMoves_of_one h hq

<<<<<<< HEAD
set_option maxHeartbeats 4000000 in
||||||| merged common ancestors
set_option maxHeartbeats 1000000 in
=======
private theorem stepMoves_of_completion {s : State} {r : Report}
    (hi : implementationCompletion (Case.task s r) (standing (Case.task s r)) r.verdict = true) :
    StepMoves s r := by
  simp only [implementationCompletion, Bool.or_eq_true, Bool.and_eq_true] at hi
  rcases hi with hb | ⟨⟨⟨hs, -⟩, -⟩, -⟩
  · exact stepMoves_of_one hb (by decide)
  · exact stepMoves_of_one hs (by decide)

set_option maxHeartbeats 1000000 in
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
/-- A taken report of the task's current run: an `RReach` stepping, settled. -/
theorem report_rfinishes_current {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : Current s r) :
    RFinishes s t r (report s t r) := by
  obtain ⟨hJ, hR⟩ := h
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  have fc : Case.current s r = true := hC
  simp only [Case.late, fc, Bool.true_and] at l3 l4 l7 l8
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, report]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_entry hJ.entry_bools, ↓ite_return l2, Bool.false_eq_true, ↓reduceIte,
    Bool.not_true, Bool.true_and, Bool.false_and, f0, g1, g2, g3, fc, l1, l3, l4, l5, l6, l7, l8, fwk,
    C5Reach.returnWork_ite]
  repeat' (first | (intro _) | with_reducible apply rfinishes_ite)
  all_goals first | with_reducible apply rfinishes_settle | with_reducible apply rfinishes_settle'
  all_goals repeat' rreach_step
  all_goals first
    | (apply C5Reach.Pre.base'; rfl)
    | exact stepMoves_of_one ‹_› (by decide)
    | exact stepMoves_of_two ‹_› (by decide) (by decide)
<<<<<<< HEAD
    | exact stepMoves_of_one (stand_of_phase ‹_› ‹_›) (by decide)
    | exact stepMoves_of_two (stands_of_phase ‹_› ‹_›) (by decide) (by decide)
||||||| merged common ancestors
=======
    | exact stepMoves_of_completion ‹_›
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d

set_option maxHeartbeats 1000000 in
/-- A taken report that is not of the task's current run: rule 17's writes alone, settled. -/
theorem report_rfinishes_left {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : ¬ Current s r) :
    RFinishes s t r (report s t r) := by
  obtain ⟨hJ, hR⟩ := h
  have f0 := Fresh.bools hJ.1.1.1.1
  obtain ⟨g1, g2, g3⟩ := OfTask.bools hJ.1.1
  obtain ⟨fw1, fw2⟩ := hJ.1.bools
  have fwk := OfTheWorker.bool hJ.1
  simp only [Case.worker] at fwk
  obtain ⟨l1, l2, l3, l4, l5, l6, l7, l8⟩ := RefusedLater.bools hR
  have fc : Case.current s r = false := Bool.eq_false_iff.mpr hC
  have hlf := RefusedLater.left hR hC
  simp only [Case.late, fc, Bool.false_and, Bool.not_false, Bool.true_and] at l3 l4 l7 l8
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ite_app, report]
  simp only [↓ite_serves hJ.1.1.1, ↓ite_entry hJ.entry_bools, ↓ite_return l2, Bool.false_eq_true, ↓reduceIte,
    Bool.not_true, Bool.not_false, Bool.false_and, Bool.and_false, Id.run_pure, f0, g1, g2, g3, fc, l1,
    l3, l4, l5, l6, l8, fwk, hlf]
  repeat' (first | (intro _) | with_reducible apply rfinishes_ite)
  all_goals first | with_reducible apply rfinishes_settle | with_reducible apply rfinishes_settle'
  all_goals repeat' rreach_step
  all_goals (apply C5Reach.Pre.base'; rfl)

theorem report_rfinishes {s : State} {t : Core.Time} {r : Report} (h : Taken s r) : RFinishes s t r (report s t r) := by
  by_cases hC : Current s r
  · exact report_rfinishes_current h hC
  · exact report_rfinishes_left h hC

/-- Rule 17's writes keep every task's shape, own pull request, state, wait and place: the walk holds of them. -/
theorem pre_main {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hc : Rows.Contract s)
    (hm : MergeContract s) (h : C5Reach.Pre s t r st) : KeepsMain { s, effects := [], «at» := t } st := by
  induction h with
  | base row h =>
    subst h
    unfold takenWith
    rw [closeOwed_eq]
    exact KeepsMain.mk (KeepsMain.refl_of (X := { s, effects := [], «at» := t }) hc hm) rfl
  | keep _ _ _ ih => exact KeepsMain.keepAttestations ih
  | merger _ _ ih =>
    unfold mergerCompleted
    dsimp only
    rw [emit_eq]
    exact KeepsMain.mk ih rfl
  | plain f hq hp ih =>
    rw [emit_eq]
    exact KeepsMain.mk ih rfl
  | rows rows hp ih => exact KeepsMain.mk ih rfl
  | lateReview ti entry c row hp ih => exact KeepsMain.tellLateReview ih
  | pullRequest T commit pr hp ih => exact KeepsMain.tellPullRequestAtAnotherHead ih
  | ite _ _ iha ihb =>
    split
    · exact iha
    · exact ihb

/-- A move of the report's task, from rule 17's writes: what `KeepsMain.moveOn` reads of it. -/
theorem move_facts {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hm : StepMoves s r)
    (hp : C5Reach.Pre s t r st) :
    (stepAt (st.s.tasks.getD (Case.index s r) default) (st.s.tasks.getD (Case.index s r) default).«at»).2 = true ∧
    (stepAt (st.s.tasks.getD (Case.index s r) default)
      (st.s.tasks.getD (Case.index s r) default).«at»).1.phase ≠ Merging := by
  have hK := C5Reach.Pre.kept hp
  obtain ⟨-, hat, hline⟩ := hK.getD (Case.index s r)
  have e : stepAt (st.s.tasks.getD (Case.index s r) default) (st.s.tasks.getD (Case.index s r) default).«at» =
      stepAt (Case.task s r) (Case.task s r).«at» := by
    rw [hat, Rows.stepAt_congr hline]
    try rfl
  rw [e]
  exact hm

/-- An `RReach` stepping is one the walk reached from the report's input. -/
theorem rreach_main {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hc : Rows.Contract s)
    (hm : MergeContract s) (hlt : Case.index s r < s.tasks.length) (h : RReach s t r st) :
    KeepsMain { s, effects := [], «at» := t } st := by
  induction h with
  | pre hp => exact pre_main hc hm hp
  | moveOn c n w hmv hp =>
    obtain ⟨hok, hph⟩ := move_facts hmv hp
    exact KeepsMain.moveOn (pre_main hc hm hp) hok hph
  | returnWork c reason n w hp =>
    have hk := pre_main hc hm hp
    exact KeepsMain.returnWork hk (by rw [hk.2.2.1]; exact hlt)
  | settleRound row by_ at' c n w hp =>
    have hk := pre_main hc hm hp
    exact KeepsMain.settleRound (KeepsMain.clearRound hk)
      (by simp only [Workflow.clearRound, putTask, List.length_set]; rw [hk.2.2.1]; exact hlt)
  | rerunPassed place w hp => exact KeepsMain.rerunPassed (pre_main hc hm hp)
  | rerunReturn c reason n w hp =>
    have hk := pre_main hc hm hp
    exact KeepsMain.returnWork (KeepsMain.clearReruns hk)
      (by simp only [Workflow.clearReruns, putTask, List.length_set]; rw [hk.2.2.1]; exact hlt)
  | endRound _ ih => exact KeepsMain.endRound ih
  | plain f _ _ ih =>
    rw [emit_eq]
    exact KeepsMain.mk ih rfl
  | ite _ _ iha ihb =>
    split
    · exact iha
    · exact ihb

/-! ## The events -/

theorem mainOut_refuse {s : State} {t : Core.Time} {X : Stepping} {status : Int64} {code w : String} {unspent : Bool}
    (h : KeepsMain { s, effects := [], «at» := t } X) : MainOut s (refuse X status code w unspent) := by
  unfold refuse
  exact mainOut_of (KeepsMain.emit h)

theorem mainOut_refuseSpent {s : State} {t : Core.Time} {X : Stepping} {r : Report} {code w : String}
    (h : KeepsMain { s, effects := [], «at» := t } X) : MainOut s (refuseSpent X r code w) :=
  mainOut_refuse (KeepsMain.spend h)

theorem mainOut_report (s : State) (t : Core.Time) (r : Report) (hc : Rows.Contract s) (hm : MergeContract s) :
    MainOut s (report s t r) := by
  have hk : KeepsMain { s, effects := [], «at» := t } { s, effects := [], «at» := t } :=
    KeepsMain.refl_of (X := { s, effects := [], «at» := t }) hc hm
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]; exact mainOut_refuse hk
  · rw [report_noRun h]
    obtain ⟨code, w, h1⟩ :=
      servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [h1]; exact mainOut_refuse hk
  · obtain ⟨w, hw⟩ := report_stale (t := t) h; rw [hw]; exact mainOut_refuseSpent hk
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h; rw [hw]; exact mainOut_refuseSpent hk
  · obtain ⟨w, hw⟩ := report_author (t := t) h; rw [hw]; exact mainOut_refuse hk
  · obtain ⟨w, hw⟩ := report_superseded (t := t) h; rw [hw]; exact mainOut_refuse hk
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h; rw [hw]; exact mainOut_refuse hk
  · obtain ⟨w, hw⟩ := report_behind (t := t) h; rw [hw]
    exact mainOut_refuse (kmn_ite (kmn_ite (KeepsMain.emit hk) (KeepsMain.owe hk)) hk)
  · obtain ⟨w, hw⟩ := report_stalePlace (t := t) h; rw [hw]; exact mainOut_refuse hk
  · rcases report_later (t := t) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]; exact mainOut_refuseSpent hk
    · rw [hw]; exact mainOut_refuse hk
  · obtain ⟨st, hR, hout⟩ := report_rfinishes (t := t) h
    rw [hout]
    exact mainOut_of (KeepsMain.settleAttestations
      (rreach_main hc hm (C5Frames.taskIndex_found (OfTask.bools h.1.1.1).2.1).1 hR))

<<<<<<< HEAD
/-- What a move of the task an own pull request's event names reads: it stands at its implementation step. -/
theorem impl_facts {T : Task} (h : ¬(standing T != Implementing) = true) :
||||||| merged common ancestors
/-- What a move of the task an own pull request's event names reads: it stands at its implementation step (the event's
first guard, which also holds every passed task). -/
theorem impl_facts {T : Task} {b c : Bool} (h : ¬(!b || standing T != Implementing || c) = true) :
=======
/-- An own pull-request event judges only the two implementation phase forms, neither at merge. -/
private theorem implementation_phase_facts {T : Task}
    (h : ¬(standing T != Implementing && standing T != StepPhase) = true) :
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
    (stepAt T T.«at»).2 = true ∧ (stepAt T T.«at»).1.phase ≠ Merging := by
<<<<<<< HEAD
  have e : standing T = Implementing := by simpa using h
  refine ⟨MergedNeverBack.stepAt_ok_of_standing e (by decide) (by decide) (by decide) (by decide) (by decide), ?_⟩
  rw [phase_of_standing e (by unfold StepPhaseOf; decide)]
  decide
||||||| merged common ancestors
  have e : standing T = Implementing := by
    simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Decidable.not_not] at h
    exact h.1.2
  refine ⟨MergedNeverBack.stepAt_ok_of_standing e (by decide) (by decide) (by decide) (by decide) (by decide), ?_⟩
  rw [phase_of_standing e (by unfold StepPhaseOf; decide)]
  decide
=======
  have hphase : standing T = Implementing ∨ standing T = StepPhase := by
    by_cases hi : standing T = Implementing
    · exact Or.inl hi
    · by_cases hs : standing T = StepPhase
      · exact Or.inr hs
      · exact False.elim (h (by simp only [Bool.and_eq_true]; exact ⟨bne_iff_ne.mpr hi, bne_iff_ne.mpr hs⟩))
  rcases hphase with h' | h' <;>
    refine ⟨MergedNeverBack.stepAt_ok_of_standing h' (by decide) (by decide) (by decide) (by decide) (by decide), ?_⟩
  · rw [phase_of_standing h' (by decide)]
    decide
  · rw [phase_of_standing h' (by decide)]
    decide

private theorem ownRequest_found {s : State} {p : PullRequestEvent}
    (h : ¬(!(taskIndex s.tasks p.task).2 ||
      stepsPassed (s.tasks.getD (taskIndex s.tasks p.task).1 default)) = true) :
    (taskIndex s.tasks p.task).1 < s.tasks.length := by
  simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Decidable.not_not] at h
  exact (C5Frames.taskIndex_found (by simpa only [Bool.not_eq_false] using h.1)).1
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d

/-- The implementing gate's own event: the task's own pull request takes the place of the state's (`gatePull`); off
implementing the merger is told (`tellMerger`, which writes no task); at implementing the implementer's record moves
the task it names on, which stands at its implementation step, or ends its hold (`endHold`, `applyOnMain`). -/
theorem mainOut_pullRequestEvent (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : Rows.Contract s)
    (hm : MergeContract s) : MainOut s (pullRequestEvent s t p) := by
  have ha : KeepsMain { s, effects := [], «at» := t }
      { s := { s with pullRequest := gatePull s.pullRequest p }, effects := [], «at» := t } :=
    KeepsMain.mk (KeepsMain.refl_of (X := { s, effects := [], «at» := t }) hc hm) rfl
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
    | exact mainOut_same hc hm []
    | exact ⟨_, rfl, ha⟩
    | (refine mainOut_of (t := t) ?_
       repeat' kmn_step)
  all_goals first
    | exact (implementation_phase_facts ‹_›).1
    | exact (implementation_phase_facts ‹_›).2
    | exact ownRequest_found (p := p) ‹_›

/-- S3's widened `pull_request` event: nothing at a fact only the round reads where no round stands or is held
(`roundOnly`); at implementing the gate's own event; elsewhere the review event or the change, then the round after it,
which skips a passed task on main (`roundEvent`'s guard, LEGION 2026-12-17 22:52Z). -/
theorem mainOut_roundEvent (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : Rows.Contract s)
    (hm : MergeContract s) : MainOut s (roundEvent s t p) := by
  have hk : KeepsMain { s, effects := [], «at» := t } { s, effects := [], «at» := t } :=
    KeepsMain.refl_of (X := { s, effects := [], «at» := t }) hc hm
  unfold roundEvent
  rcases hT : taskIndex s.tasks p.task with ⟨ti, found⟩
  have hfound : found = true → ti < s.tasks.length := fun hf => by
    have := (C5Frames.taskIndex_found (l := s.tasks) (id := p.task) (by rw [hT]; exact hf)).1
    rwa [hT] at this
  simp only [Id.run_pure, Id.run_bind]
  cases found
  · simp only [Bool.not_false, ↓reduceIte]
    exact mainOut_same hc hm []
  have hti := hfound rfl
  simp only [Bool.not_true, Bool.false_eq_true, ↓reduceIte]
  split
  · exact mainOut_same hc hm []
  split
  · exact mainOut_pullRequestEvent s t p hc hm
  have hE : ∀ X : Stepping, KeepsMain { s, effects := [], «at» := t } X → ∀ by_ : String,
      KeepsMain { s, effects := [], «at» := t }
        (if (onMain (s.tasks.getD ti default) && stepsPassed (s.tasks.getD ti default)) = true then X
         else roundAfter X ti by_) := by
    intro X hX by_
    split
    · exact hX
    · exact KeepsMain.roundAfter hX (by rw [hX.2.2.1]; exact hti)
  refine mainOut_of (t := t) (hE _ ?_ _)
  split
  · exact KeepsMain.reviewOn hk hti
  · exact KeepsMain.changeOn hk

/-- Go's `Step` at a `pull_request` event: the implementing gate's own event, or the widened one (S3). -/
theorem mainOut_pullRequestStep (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : Rows.Contract s)
    (hm : MergeContract s) : MainOut s (pullRequestStep s t p) := by
  unfold pullRequestStep
  split
  · exact mainOut_pullRequestEvent _ _ _ hc hm
  · exact mainOut_roundEvent _ _ _ hc hm

set_option maxHeartbeats 1000000 in
/-- One start pass keeps the walk: the old start loop of `agentAvailable`, pass by pass. -/
theorem _root_.Workflow.KeepsMain.startPass {a x : Stepping} {g : Int64} {p : Option WorkPoint}
    (h : KeepsMain a x) : KeepsMain a (startPass x g p) := by
  unfold Workflow.startPass
  simp only [Id.run_bind, id_bind, id_pure, id_run]
  repeat' kmn_step

/-- The start passes (`startPasses`, LEGION 2026-12-19 11:23:24Z) keep the walk; `kmn_step` takes them by this lemma. -/
theorem _root_.Workflow.KeepsMain.startPasses {a x : Stepping} {g : Int64} {p : Option WorkPoint} {n : Nat}
    (h : KeepsMain a x) : KeepsMain a (startPasses g p n x) :=
  StartPasses.startPasses_induct (P := KeepsMain a) g p (fun _ hy => KeepsMain.startPass hy) n x h

set_option maxHeartbeats 1000000 in
theorem mainOut_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hc : Rows.Contract s) (hm : MergeContract s) : MainOut s (agentAvailable s at_ g point) := by
  unfold agentAvailable
  split
  · exact mainOut_same hc hm []
  · simp only [Id.run_bind, id_bind, id_pure, id_run]
    repeat' split
    all_goals first
      | exact mainOut_same hc hm []
      | (refine mainOut_of (t := at_) ?_
         repeat' kmn_step)

/-- An `AwaitAgent` changes nothing, owes its start at once (`enterReady`), or holds it in a wait (`waitAgent`):
`AwaitAgentRepeat.awaitAgent_cases`. -/
theorem mainOut_awaitAgent (s : State) (t : Core.Time) (start : Owe) (hc : Rows.Contract s) (hm : MergeContract s) :
    MainOut s (awaitAgent s t start) := by
  have hk : KeepsMain { s, effects := [], «at» := t } { s, effects := [], «at» := t } :=
    KeepsMain.refl_of (X := { s, effects := [], «at» := t }) hc hm
  have hE : ∀ ti, taskIndex s.tasks start.task = (ti, true) →
      EnterMain { s, effects := [], «at» := t } (s.tasks.getD ti default) := fun ti hti => by
    have h := KeepsMain.fresh_id hk start.task
    rwa [hti] at h
  rcases AwaitAgentRepeat.awaitAgent_cases s t start with h | ⟨ti, stp, hT, -, -, h⟩ | ⟨ti, stp, since, hT, -, h⟩ <;>
    rw [h]
  · exact mainOut_same hc hm []
  · exact mainOut_of (KeepsMain.enterReady hk (hE ti hT.1))
  · exact mainOut_of (KeepsMain.waitAgent (KeepsMain.forgetRunningAgent (KeepsMain.mootOwed hk)) (hE ti hT.1))

/-- The owner's sign-off: a refusal writes no task, and otherwise the acceptance's row is written and the settle of the
attestations runs, each of whose rounds runs the sign-off pass (INFRA-6532 S4). -/
theorem mainOut_signOff (s : State) (t : Core.Time) (task : String) (hc : Rows.Contract s) (hm : MergeContract s) :
    MainOut s (signOff s t task) := by
  have hk : KeepsMain { s, effects := [], «at» := t } { s, effects := [], «at» := t } :=
    KeepsMain.refl_of (X := { s, effects := [], «at» := t }) hc hm
  unfold signOff
  dsimp only
  split
  · exact mainOut_refuse hk
  · exact mainOut_of (KeepsMain.settleAttestations (KeepsMain.mk hk rfl))

/-- A move back of the task at `ti`, which stands in the list: written at an earlier place, waiting for nothing, its
count raised, in its state and with its own pull request's facts, then entered there. -/
theorem KeepsMain.moveBack {a x : Stepping} {ti : Nat} {target : Int64} {reason : String} {n : Notice}
    {w : StepRecord} (h : KeepsMain a x) (hti : ti < x.s.tasks.length) :
    KeepsMain a (moveBack x ti target reason n w) := by
  have hT : TaskMain a.s ti { x.s.tasks.getD ti default with
      wait := "", «at» := target, pass := (x.s.tasks.getD ti default).pass + 1 } :=
    TaskMain.waitOff (h.task ti) rfl rfl rfl rfl (by kmn_dec)
  have hP : KeepsMain a { x with s.tasks := putTask x.s.tasks ti { x.s.tasks.getD ti default with
      wait := "", «at» := target, pass := (x.s.tasks.getD ti default).pass + 1 } } :=
    KeepsMain.put h rfl hT
  have hE : EnterMain a { x.s.tasks.getD ti default with
      wait := "", «at» := target, pass := (x.s.tasks.getD ti default).pass + 1 } :=
    EnterMain.waitOff (KeepsMain.fresh_at h hti) rfl rfl rfl rfl (by kmn_dec)
  unfold Workflow.moveBack
  exact KeepsMain.emit (KeepsMain.enter hP hE)

/-- A move back makes no task verifying or done: its refusal writes none, and its move enters a task at an earlier
place, waiting for nothing. -/
theorem mainOut_backward (s : State) (t : Core.Time) (b : Backward) (hc : Rows.Contract s) (hm : MergeContract s) :
    MainOut s (backward s t b) := by
  have hk : KeepsMain { s, effects := [], «at» := t } { s, effects := [], «at» := t } :=
    KeepsMain.refl_of (X := { s, effects := [], «at» := t }) hc hm
  unfold backward
  split
  · exact mainOut_refuse hk
  · rename_i ti target hj
    have hti := (S6Judge.backwardJudge_applied hj).index
    refine mainOut_of (t := t) ?_
    unfold applyBackward
    dsimp only
    refine kmn_ite ?_ (KeepsMain.emit ?_) <;> refine KeepsMain.moveBack ?_ ?_ <;> split
    all_goals first
      | exact KeepsMain.emit (KeepsMain.mk hk rfl)
      | exact KeepsMain.mk hk rfl
      | (rw [emit_eq]; exact hti)
      | exact hti

/-- A lost worker's point (`keepLost`) writes the lost workers alone. -/
theorem KeepsMain.keepLost {a x : Stepping} {l : Option LostWorker} (h : KeepsMain a x) :
    KeepsMain a (keepLost x l) := by
  obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq x l
  rw [hk]
  exact KeepsMain.mk h rfl

/-- What a retry's or a lost worker's decision does makes no task verifying or done: a start held again sets only its
task's wait for its agent, a start held for the children writes its task awaiting them, a step entered enters a task as
a move's entry does, and an owe, a re-send or the notice of a stop writes no task. -/
theorem mainOut_restartOut (s : State) (t : Core.Time) (j : Restart) (hc : Rows.Contract s) (hm : MergeContract s)
    (hrh : ∀ ti start since, j = .rehold ti start since → ti < s.tasks.length)
    (hen : ∀ ti fresh reason, j = .enter ti fresh reason → ti < s.tasks.length) :
    MainOut s (restartOut s t j) := by
  have hk : KeepsMain { s, effects := [], «at» := t } { s, effects := [], «at» := t } :=
    KeepsMain.refl_of (X := { s, effects := [], «at» := t }) hc hm
  cases j with
  | refused status code words => exact mainOut_refuse hk
  | nothing => exact mainOut_same hc hm []
  | rehold ti start since =>
    exact mainOut_of (KeepsMain.waitAgent (KeepsMain.forgetRunningAgent (KeepsMain.mootOwed hk))
      (KeepsMain.fresh_at hk (hrh ti start since rfl)))
  | reowe o lost =>
    rw [S6Judge.restartOut_reowe_eq]
    exact mainOut_of (KeepsMain.owe (KeepsMain.keepLost hk))
  | resend o => exact mainOut_of (KeepsMain.emit hk)
  | enter ti fresh reason =>
    rw [S6Judge.restartOut_enter_eq]
    exact mainOut_of (KeepsMain.enter hk (KeepsMain.fresh_at hk (hen ti fresh reason rfl)))
  | stopped o lost limit =>
    rw [S6Judge.restartOut_stopped_eq]
    exact mainOut_of (KeepsMain.emit (KeepsMain.keepLost hk))
  | awaitChildren ti reason =>
    rw [S6Judge.restartOut_awaitChildren_eq]
    exact mainOut_of (KeepsMain.awaitChildren hk (hk.task ti))

/-- Every step of the copy, from a state whose tasks meet the rows' contract and the loader's contract on tasks that
merge, writes a stepping the walk reaches. -/
theorem step_mainOut (s : State) (e : Event) (hc : Rows.Contract s) (hm : MergeContract s) :
    MainOut s (step s e) := by
  have hk : ∀ t : Core.Time, KeepsMain { s, effects := [], «at» := t } { s, effects := [], «at» := t } :=
    fun t => KeepsMain.refl_of (X := { s, effects := [], «at» := t }) hc hm
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · simp only [h1, ↓reduceIte]
    exact mainOut_report _ _ _ hc hm
  by_cases h2 : (e.kind == EventDelivered) = true
  · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]
    exact mainOut_of (KeepsMain.closeOwed (hk 0))
  by_cases h3 : (e.kind == EventPullRequest) = true
  · simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]
    exact mainOut_pullRequestStep _ _ _ hc hm
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte]
    exact mainOut_agentAvailable _ _ _ _ hc hm
  by_cases h7 : (e.kind == EventAwaitAgent) = true
  · simp only [h1, h2, h3, h4, h7, Bool.false_eq_true, ↓reduceIte]
    exact mainOut_awaitAgent _ _ _ hc hm
  by_cases h8 : (e.kind == EventSettle) = true
  · simp only [h1, h2, h3, h4, h7, h8, Bool.false_eq_true, ↓reduceIte]
    unfold settle
    exact mainOut_of (KeepsMain.returnLacking (Rows.oweCarriedReruns_induct _ (KeepsMain.joinCarried
      (KeepsMain.releaseHeldRetro (KeepsMain.endOverRuns (KeepsMain.settleAttestations
        (KeepsMain.releaseVerifying (hk e.«at»))))))
      (fun _ _ _ hx => KeepsMain.oweRerun hx)))
  by_cases h9 : (e.kind == EventSettleStart) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]
    unfold settleStart
    exact mainOut_of (KeepsMain.endOverRuns (hk e.«at»))
  by_cases h6 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact mainOut_agentAvailable _ _ _ _ hc hm
  by_cases h10 : (e.kind == EventSignOff) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, Bool.false_eq_true, ↓reduceIte]
    exact mainOut_signOff _ _ _ hc hm
  by_cases h11 : (e.kind == EventBackward) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, Bool.false_eq_true, ↓reduceIte]
    exact mainOut_backward _ _ _ hc hm
  by_cases h12 : (e.kind == EventRetry) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, Bool.false_eq_true, ↓reduceIte]
    exact mainOut_restartOut _ _ _ hc hm (fun _ _ _ hj => (S6Judge.retryJudge_rehold hj).index)
      (fun _ _ _ hj => (S6Judge.retryJudge_enter hj).index)
  by_cases h13 : (e.kind == EventWorkerLost) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, h13, Bool.false_eq_true, ↓reduceIte]
    exact mainOut_restartOut _ _ _ hc hm
      (fun _ _ _ hj => by exact absurd hj (S6Judge.workerLostJudge_ne_rehold _ _ _ _ _ _))
      (fun _ _ _ hj => by exact absurd hj (S6Judge.workerLostJudge_ne_enter _ _ _ _ _ _))
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, h13, Bool.false_eq_true, ↓reduceIte]
    exact mainOut_same hc hm []

/-- A step keeps the loader's contract on tasks that merge. -/
theorem step_keeps_mergeContract {s : State} {e : Event} (hc : Rows.Contract s) (hm : MergeContract s) :
    MergeContract (step s e).1 :=
  mergeContract_of (step_mainOut s e hc hm)

end DoneKept

open DoneKept

/-- 7a(2): the copy's `step` makes a task that merges verifying or done only once its own work is on main. -/
theorem merging_done_on_main : MergingDoneOnMain step :=
  fun s e hc hm => mergingDoneOnMainAt_of (step_mainOut s e hc hm)

/-- Every state a run of the copy's `step` reaches from a state that meets the rows' contract and the loader's contract
on tasks that merge meets both. -/
theorem run_keeps_contracts {s : State} (es : List Event) (hc : Rows.Contract s) (hm : MergeContract s) :
    Rows.Contract (DoneKept.runOf step s es) ∧ MergeContract (DoneKept.runOf step s es) := by
  induction es generalizing s with
  | nil => exact ⟨hc, hm⟩
  | cons e es ih =>
    exact ih (Workflow.MergedNeverBack.step_keeps_contract (e := e) hc).2 (step_keeps_mergeContract hc hm)

/-- 7a(2) at each step of every run of the copy's `step`. -/
theorem run_merging_done_on_main : RunMergingDoneOnMain step := by
  intro s es hc hm k _
  obtain ⟨hc', hm'⟩ := run_keeps_contracts (es.take k) hc hm
  exact merging_done_on_main _ _ hc' hm'

/-- 7a whole over every step of the copy: (1) `done_only_through_attestation`, (2) `merging_done_on_main`, (3)
`unattested_done_past_last`. -/
theorem done_only_as_r7 : DoneOnlyAsR7 step :=
  ⟨done_only_through_attestation, merging_done_on_main, unattested_done_past_last⟩

/-- info: 'Workflow.merging_done_on_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merging_done_on_main
/-- info: 'Workflow.run_merging_done_on_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_merging_done_on_main
/-- info: 'Workflow.done_only_as_r7' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms done_only_as_r7

end Workflow
