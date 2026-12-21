import Cores.ProgressLine.Workflow.ProgressPullKeptReport
import Cores.ProgressLine.Workflow.StartRunFrame

namespace ProgressLine
open _root_.Workflow

/-!
# `PullKept` over every event of the copy's `step` (INFRA-6532)

The walk `KeepsPQ` (`ProgressPullKeptWalk.lean`) through each event of `step`: a taken report's stepping
(`PullKeptReport.ReachQ`, `ProgressPullKeptReport.lean`) keeps it, each row it writes of no task running at its merge
where the record holds no pull request (`PullKeptReport.key_safe`); `pullKept_of_keeps` reads `PullKept` off the
walk's end.
-/

namespace Workflow

open DoneOnly PassedNoMerge Progress

namespace PullKeptReport

open C5Reach

/-! ## A taken report keeps the walk -/

theorem phaseAt_congr {u v : Task} (hat : u.«at» = v.«at») (hl : u.line = v.line) : phaseAt u = phaseAt v := by
  unfold phaseAt stepAt
  rw [hat, hl]

theorem places_mem {l l' : List Task} (h : Places l' = Places l) {u : Task} (hu : u ∈ l') :
    ∃ v ∈ l, v.id = u.id ∧ v.«at» = u.«at» ∧ v.line = u.line ∧ v.state = u.state := by
  have hm : (u.id, u.«at», u.line, u.state, u.wait) ∈ Places l := by
    rw [← h]
    unfold Places
    exact List.mem_map_of_mem hu
  unfold Places at hm
  obtain ⟨v, hv, he⟩ := List.mem_map.1 hm
  simp only [Prod.mk.injEq] at he
  exact ⟨v, hv, he.1, he.2.1, he.2.2.1, he.2.2.2.1⟩

/-- In a stepping that keeps the input's places, where the record holds no pull request, no task of a merger's case
key's task runs at its merge (`taken_row_safe`). -/
theorem key_safe {s : State} {r : Report} {l : List Task} (hK : PullKept s) (hN : (s.tasks.map (·.id)).Nodup)
    (hT : Taken s r) (hO : ReportOwnRun s r) (hk : Places l = Places s.tasks) {w : Row} (hw : CaseKey s r w)
    (hp : s.pullRequest.state = "") (hr : w.role = Merger) :
    ∀ u ∈ l, u.id = w.task → ¬ (u.state = TaskRunning ∧ phaseAt u = Merging) := by
  rintro u hu hid ⟨hst, hph⟩
  obtain ⟨v, hv, h1, h2, h3, h4⟩ := places_mem hk hu
  exact taken_row_safe hT hp hO hK.roles hN ((Case.row_role s r).symm.trans (hw.2.symm.trans hr)) v hv
    (h1.trans (hid.trans hw.1))
    ⟨h4.trans hst, (phaseAt_congr h2 h3).trans hph⟩

theorem preQ_keepsPQ {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hK : PullKept s)
    (hN : (s.tasks.map (·.id)).Nodup) (hT : Taken s r) (hO : ReportOwnRun s r) (h : PreQ s t r st) :
    KeepsPQ { s, effects := [], «at» := t } st [] := by
  have h0 : KeepsPQ { s, effects := [], «at» := t } { s, effects := [], «at» := t } [] :=
    KeepsPQ.refl _ hN hK.roles hK.sorted hK.merger []
  induction h with
  | base row h hk =>
    subst h
    unfold takenWith
    refine KeepsPQ.closeOwed (KeepsPQ.row (x := { s, effects := [], «at» := t }) h0 rfl rfl rfl ?_)
    intro hp hr _
    exact Or.inr fun u hu _ hid _ => key_safe hK hN hT hO rfl hk hp hr u hu hid
  | keep ti kept _ ih => exact KeepsPQ.keepAttestations ih
  | merger entry _ ih => exact KeepsPQ.mergerCompleted (KeepsPQ.upd ih rfl rfl rfl)
  | plain f _ _ ih => exact KeepsPQ.emit ih
  | rows w hp hk ih =>
    refine KeepsPQ.row ih rfl rfl rfl ?_
    intro hs hr _
    exact Or.inr fun u hu _ hid _ => key_safe hK hN hT hO (Pre.kept (PreQ.toPre hp)).1 hk hs hr u hu hid
  | lateReview ti entry c row _ ih => exact KeepsPQ.tellLateReview ih
  | pullRequest T commit pr _ ih => exact KeepsPQ.tellPullRequestAtAnotherHead ih
  | ite _ _ iha ihb =>
    split
    · exact iha
    · exact ihb

theorem reachQ_keepsPQ {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hK : PullKept s)
    (hN : (s.tasks.map (·.id)).Nodup) (hT : Taken s r) (hO : ReportOwnRun s r) (h : ReachQ s t r st) :
    KeepsPQ { s, effects := [], «at» := t } st [] := by
  have hti : Case.index s r < s.tasks.length := (taskIndex_found_proof (OfTask.bools hT.1.1.1).2.1).1
  have hlen : ∀ {x : Stepping}, PreQ s t r x → Case.index s r < x.s.tasks.length := fun hp => by
    have h1 := congrArg List.length (Pre.kept (PreQ.toPre hp)).1
    simp only [Places, List.length_map] at h1
    rw [h1]
    exact hti
  induction h with
  | pre hp => exact preQ_keepsPQ hK hN hT hO hp
  | moveOn c n w hp => exact KeepsPQ.moveOn (preQ_keepsPQ hK hN hT hO hp)
  | returnWork c reason n w hp => exact KeepsPQ.returnWork (preQ_keepsPQ hK hN hT hO hp) (hlen hp)
  | settleRound row before at' c n w hp hk =>
    refine KeepsPQ.settleRound (preQ_keepsPQ hK hN hT hO hp) (hlen hp) ?_
    intro hs hr _
    exact Or.inr (key_safe hK hN hT hO (Pre.kept (PreQ.toPre hp)).1 hk hs hr)
  | plain f _ _ ih => exact KeepsPQ.emit ih
  | ite _ _ iha ihb =>
    split
    · exact iha
    · exact ihb

end PullKeptReport

/-! ## `PullKept` of a walk's end -/

open PullKeptWalk in
/-- **A stepping the walk reaches from a state that keeps `PullKept` keeps it**, where its open runs are a sublist of
the start's at the same generation (`step_runs_sublist`): the pull request, the lines and the rows' order kept, and,
with no pull request recorded, no task running at its merge whose merger's row is completed (`KeepsPQ.done`). -/
theorem pullKept_of_keeps {a X : Stepping} (hK : PullKept a.s) (h : KeepsPQ a X [])
    (hsub : X.s.openRuns.Sublist a.s.openRuns) (hg : X.s.generation = a.s.generation) : PullKept X.s := by
  have hshape : ∀ u ∈ X.s.tasks, ∃ v ∈ a.s.tasks, v.id = u.id ∧ v.line = u.line := by
    intro u hu
    have hs : shape u ∈ X.s.tasks.map shape := List.mem_map_of_mem hu
    rw [h.pn.shapes] at hs
    obtain ⟨v, hv, he⟩ := List.mem_map.1 hs
    obtain ⟨h1, -, h3⟩ := shape_eq he
    exact ⟨v, hv, h1, h3⟩
  refine ⟨?_, ?_, ?_, ?_, h.sorted⟩
  · unfold PullDomain
    rw [h.pr]
    exact hK.domain
  · intro u hu
    obtain ⟨v, hv, -, hl⟩ := hshape u hu
    rw [← hl]
    exact hK.roles v hv
  · intro r hr hrg u hu hid hph
    obtain ⟨v, hv, hvid, hl⟩ := hshape u hu
    refine hK.runs r (hsub.subset hr) (hrg.trans hg) v hv (hvid.trans hid) ?_
    have he : stepAt v r.place = stepAt u r.place := by unfold stepAt; rw [hl]
    rw [he]
    exact hph
  · intro u hu hd hp
    rw [h.pr] at hp
    exact h.done hp u hu List.not_mem_nil hd

/-! ## Every event of `step` -/

namespace PullKeptStep

open PullKeptReport PullKeptWalk

/-- What `PullKept` reads of a step's output: the end of a walk from a stepping of the input state. -/
def PQOut (s : State) (out : State × List Effect) : Prop :=
  ∃ a X : Stepping, a.s = s ∧ KeepsPQ a X [] ∧ out.1 = X.s

theorem pqOut_of {s : State} {a X : Stepping} (h : KeepsPQ a X []) (hs : a.s = s) (E : List Effect) :
    PQOut s (X.s, E) := ⟨a, X, hs, h, rfl⟩

theorem pqOut_same {s : State} {out : State × List Effect} (hK : PullKept s) (hN : (s.tasks.map (·.id)).Nodup)
    (h : out.1 = s) : PQOut s out :=
  ⟨{ s, effects := [], «at» := 0 }, { s, effects := [], «at» := 0 }, rfl,
    KeepsPQ.refl _ hN hK.roles hK.sorted hK.merger [], h⟩

theorem pqOut_refuse {s : State} {a X : Stepping} {status : Int64} {code w : String} (h : KeepsPQ a X [])
    (hs : a.s = s) : PQOut s (refuse X status code w) :=
  pqOut_of (KeepsPQ.emit (f := { (default : Effect) with kind := EffectRefuse, refuse := { status, code, words := w } })
    h) hs _

theorem pqOut_refuseSpent {s : State} {a X : Stepping} {r : Report} {code w : String} (h : KeepsPQ a X [])
    (hs : a.s = s) : PQOut s (refuseSpent X r code w) :=
  pqOut_refuse (KeepsPQ.spend h) hs

/-- A report's output: a refusal, the state it reads, or a taken report's stepping settled (`report_takenQ`). -/
theorem pqOut_report (s : State) (t : Core.Time) (r : Report) (hK : PullKept s) (hN : (s.tasks.map (·.id)).Nodup)
    (hO : ReportOwnRun s r) : PQOut s (report s t r) := by
  have hk : KeepsPQ { s, effects := [], «at» := t } { s, effects := [], «at» := t } [] :=
    KeepsPQ.refl _ hN hK.roles hK.sorted hK.merger []
  rcases report_cases s r with h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]
    exact pqOut_refuse hk rfl
  · rw [report_noRun h]
    rcases servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
      with h1 | ⟨code, w, h1⟩
    · rw [h1]
      exact pqOut_same hK hN rfl
    · rw [h1]
      exact pqOut_refuse hk rfl
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw]
    exact pqOut_refuseSpent hk rfl
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw]
    exact pqOut_refuseSpent hk rfl
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]
    exact pqOut_refuse hk rfl
  · obtain ⟨hW, hsup⟩ := h
    have f0 := (Fresh.bools hW.1.1.1).1
    obtain ⟨g1, g2, g3⟩ := OfTask.bools hW.1
    have fwk := OfTheWorker.bool hW
    simp only [Case.worker] at fwk
    navigate [↓ite_serves hW.1.1, f0, g1, g2, g3, fwk, hsup]
    exact pqOut_refuse hk rfl
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]
    exact pqOut_refuse hk rfl
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]
    exact pqOut_refuse (kq_ite (kq_ite (KeepsPQ.emit hk) (KeepsPQ.owe hk)) hk) rfl
  · rcases report_later (t := t) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]
      exact pqOut_refuseSpent hk rfl
    · rw [hw]
      exact pqOut_refuse hk rfl
  · obtain ⟨st, hR, hout⟩ := report_takenQ (t := t) h
    rw [hout]
    exact pqOut_of (KeepsPQ.settleAttestations (reachQ_keepsPQ hK hN h hO hR)) rfl _

theorem pqOut_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint) (hK : PullKept s)
    (hN : (s.tasks.map (·.id)).Nodup) : PQOut s (agentAvailable s at_ g point) := by
  have hk : KeepsPQ { s, effects := [], «at» := at_ } { s, effects := [], «at» := at_ } [] :=
    KeepsPQ.refl _ hN hK.roles hK.sorted hK.merger []
  unfold agentAvailable
  split
  · exact pqOut_same hK hN rfl
  · simp only [Id.run_bind, Rows.id_bind, Rows.id_pure, Rows.id_run]
    repeat' split
    all_goals first
      | exact pqOut_same hK hN rfl
      | (refine pqOut_of (a := { s, effects := [], «at» := at_ }) ?_ rfl _
         repeat' kq_step
         all_goals first
           | exact hk
           | exact KeepsPN.refl _ hN
           | (refine KeepsPQ.pn (ex := []) ?_
              repeat' kq_step
              all_goals first | exact hk | exact KeepsPN.refl _ hN))

/-- An `AwaitAgent` changes nothing, ends the task's wait (and owes its start at once, `enterReady`), or holds it in
a wait (`waitAgent`): `AwaitAgentRepeat.awaitAgent_cases`. -/
theorem pqOut_awaitAgent (s : State) (t : Core.Time) (start : Owe) (hK : PullKept s)
    (hN : (s.tasks.map (·.id)).Nodup) : PQOut s (awaitAgent s t start) := by
  have hk : KeepsPQ { s, effects := [], «at» := t } { s, effects := [], «at» := t } [] :=
    KeepsPQ.refl _ hN hK.roles hK.sorted hK.merger []
  have hE : ∀ ti, taskIndex s.tasks start.task = (ti, true) →
      EnterPN { s, effects := [], «at» := t } (s.tasks.getD ti default) := fun ti hti => by
    have h := EnterPN.fresh_ref (E := []) (t := t) hN start.task
    rwa [hti] at h
  have hKE : ∀ ti, KeepsPQ { s, effects := [], «at» := t }
      { s := AwaitAgentRepeat.endWait s ti, effects := [], «at» := t } [] := fun ti =>
    KeepsPQ.putSame (i := ti) (T := { s.tasks.getD ti default with wait := "" }) hk rfl rfl rfl rfl rfl rfl rfl
      (TaskPN.congr (hk.pn.task ti) rfl rfl)
  rcases AwaitAgentRepeat.awaitAgent_cases s t start with h | ⟨ti, -, -, -, -, h⟩ | ⟨ti, stp, hT, -, -, h⟩ |
      ⟨ti, stp, since, hT, -, h⟩ <;> rw [h]
  · exact pqOut_same hK hN rfl
  · exact pqOut_same hK hN rfl
  · refine pqOut_of (a := { s, effects := [], «at» := t }) ?_ rfl _
    exact KeepsPQ.enterReady (hKE ti) (EnterPN.congr (hE ti hT.1) rfl rfl)
  · refine pqOut_of (a := { s, effects := [], «at» := t }) ?_ rfl _
    refine KeepsPQ.waitAgent (KeepsPQ.forgetRunningAgent (KeepsPQ.mootOwed hk)) (hE ti hT.1) ?_
    intro hp _
    exact nmd_congr (hk.nmd_getD ti hp List.not_mem_nil) (by simp only [rows_forgetRunningAgent, rows_mootOwed]) rfl
      rfl rfl rfl

/-- The state of an event's output, as the end of a walk from `a` (`kqR_mk`, `kqR_state`). -/
def KeepsPQR (a : Stepping) (p : State × List Effect) : Prop :=
  ∃ (E : List Effect) (t : Core.Time), KeepsPQ a ⟨p.1, E, t⟩ []

theorem kqR_mk {a x : Stepping} {l : List Effect} (h : KeepsPQ a x []) : KeepsPQR a (x.s, l) := ⟨x.effects, x.«at», h⟩

theorem kqR_state {a : Stepping} {e : State} {l : List Effect} (h : KeepsPQ a ⟨e, [], 0⟩ []) : KeepsPQR a (e, l) :=
  ⟨[], 0, h⟩

/-- The own pull request's event, from the stepping whose pull request it writes (`PullRecorded`: a state the record
writes, so `MergerKept` holds of it at once). -/
theorem pullKept_pullRequestEvent (s : State) (at_ : Core.Time) (p : PullRequestEvent) (hK : PullKept s)
    (hN : (s.tasks.map (·.id)).Nodup) (hP : PullRecorded p)
    (hsub : (pullRequestEvent s at_ p).1.openRuns.Sublist s.openRuns)
    (hg : (pullRequestEvent s at_ p).1.generation = s.generation) : PullKept (pullRequestEvent s at_ p).1 := by
  by_cases hown : p.own = true
  · have hrec := hP hown
    have hne : p.pullRequest.state ≠ "" := by
      rcases hrec with h | h | h <;> rw [h] <;> decide
    have hKa : PullKept { s with pullRequest := p.pullRequest } :=
      ⟨Or.inr hrec, hK.roles, hK.runs, fun _ _ _ => hne, hK.sorted⟩
    have h0 : KeepsPQ { s := { s with pullRequest := p.pullRequest }, effects := [], «at» := at_ }
        { s := { s with pullRequest := p.pullRequest }, effects := [], «at» := at_ } [] :=
      KeepsPQ.refl _ hN hKa.roles hKa.sorted hKa.merger []
    have hX : KeepsPQR { s := { s with pullRequest := p.pullRequest }, effects := [], «at» := at_ }
        (pullRequestEvent s at_ p) := by
      ok_unfold [Workflow.pullRequestEvent]
      simp only [hown, Bool.not_true, Bool.false_eq_true, ↓reduceIte]
      repeat' split
      all_goals
        first | apply kqR_mk | apply kqR_state
        repeat' kq_step
        all_goals first
          | exact h0
          | exact KeepsPQ.upd h0 rfl rfl rfl
          | exact EnterPN.fresh_ref hN _
    obtain ⟨E, t, hX⟩ := hX
    exact pullKept_of_keeps hKa hX hsub hg
  · have he : pullRequestEvent s at_ p = (s, []) := by
      unfold pullRequestEvent
      simp only [Bool.not_eq_true] at hown
      simp [hown]
    rw [he]
    exact hK

/-- **Every event of the copy's `step` keeps `PullKept`**, from a state with distinct task ids, under the contracts a
fact reads: a report's row is of its task where its role gives its task no place (`ReportOwnRun`), an own pull
request's state is one the record writes (`PullRecorded`). -/
theorem step_pullKept (s : State) (e : Event) (hK : PullKept s) (hN : (s.tasks.map (·.id)).Nodup)
    (hR : e.kind = EventReport → ReportOwnRun s e.report)
    (hP : e.kind = EventPullRequest → PullRecorded e.pullRequest) : PullKept (step s e).1 := by
  have hsr := step_runs_sublist s e
  by_cases h3 : e.kind = EventPullRequest
  · have he : step s e = pullRequestEvent s e.«at» e.pullRequest := by
      unfold step
      have h1 : (e.kind == EventReport) = false := by rw [h3]; decide
      have h2 : (e.kind == EventDelivered) = false := by rw [h3]; decide
      have h3' : (e.kind == EventPullRequest) = true := by rw [h3]; decide
      simp only [h1, h2, h3', Bool.false_eq_true, ↓reduceIte]
    rw [he] at hsr ⊢
    exact pullKept_pullRequestEvent s _ _ hK hN (hP h3) hsr.1 hsr.2
  have hO : PQOut s (step s e) := by
    have hk : ∀ t, KeepsPQ { s, effects := [], «at» := t } { s, effects := [], «at» := t } [] := fun _ =>
      KeepsPQ.refl _ hN hK.roles hK.sorted hK.merger []
    have h3' : (e.kind == EventPullRequest) = false := by simpa using h3
    unfold step
    by_cases h1 : (e.kind == EventReport) = true
    · simp only [h1, ↓reduceIte]
      exact pqOut_report _ _ _ hK hN (hR (by simpa using h1))
    by_cases h2 : (e.kind == EventDelivered) = true
    · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]
      exact pqOut_of (KeepsPQ.closeOwed (hk 0)) rfl _
    by_cases h4 : (e.kind == EventAgentAvailable) = true
    · simp only [h1, h2, h3', h4, Bool.false_eq_true, ↓reduceIte]
      exact pqOut_agentAvailable _ _ _ _ hK hN
    by_cases h7 : (e.kind == EventAwaitAgent) = true
    · simp only [h1, h2, h3', h4, h7, Bool.false_eq_true, ↓reduceIte]
      exact pqOut_awaitAgent _ _ _ hK hN
    by_cases h8 : (e.kind == EventSettle) = true
    · simp only [h1, h2, h3', h4, h7, h8, Bool.false_eq_true, ↓reduceIte]
      unfold settle
      exact pqOut_of (KeepsPQ.returnLacking (KeepsPQ.joinCarried (KeepsPQ.releaseHeldRetro (KeepsPQ.endOverRuns
        (KeepsPQ.settleAttestations (hk e.«at»)))))) rfl _
    by_cases h9 : (e.kind == EventSettleStart) = true
    · simp only [h1, h2, h3', h4, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]
      unfold settleStart
      exact pqOut_of (KeepsPQ.endOverRuns (hk e.«at»)) rfl _
    by_cases h6 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
    · simp only [h1, h2, h3', h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
      exact pqOut_agentAvailable _ _ _ _ hK hN
    · simp only [h1, h2, h3', h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
      exact pqOut_same hK hN rfl
  obtain ⟨a, X, ha, hX, hout⟩ := hO
  subst ha
  rw [hout] at hsr ⊢
  exact pullKept_of_keeps hK hX hsr.1 hsr.2

end PullKeptStep

end Workflow

/--
info: 'ProgressLine.Workflow.PullKeptReport.reachQ_keepsPQ' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.PullKeptReport.reachQ_keepsPQ

/--
info: 'ProgressLine.Workflow.pullKept_of_keeps' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.pullKept_of_keeps

/--
info: 'ProgressLine.Workflow.PullKeptStep.step_pullKept' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.PullKeptStep.step_pullKept

end ProgressLine
