import Cores.Workflow.DoneOnlyWalk
import Cores.Workflow.S6Judge

/-!
# Over every step: a task is made done only through the settle of the attestations

LEGION's decision of 2026-12-16 16:46Z (INFRA-3570): a revoked input "becomes done again only as any task does, through
`finishAttested`". `done_only_through_attestation` states it over every event of the copy's `step`, from every state
with distinct task ids on a plan that attests: a task that does not merge, done in the output and not done in the
input, holds a pass from every attester that reads it, in the output's evidence, at the task's passed head in the
output and read at a head of the attester's (`AttestedByAll`, the passes the gate of the settle reads): guarantee 7a(1)
of INFRA-3570's plan, CHECK's assumption DK-6. Work that is an existing pull request (`Task.pullRequestWork`) is
finished as Go's gate finishes it (`workflow/attest.go:1218-1227`): its work is on main, or its pull request's head is
its nonempty passed head and each of its own attesting steps holds a current pass there (`OwnDone`); the ordinary
clause is unchanged.

The proof: before a step makes any task done it may write evidence (`keepAttestations` in rule 17, a reviewer's
approval or rejection in `applyRound`, through `settleRound` or an existing pull request's event,
`settleReportedPullRequestReview`), and it makes no task done that does not merge (`NoNew`); from there every function
keeps `KeepsDone` (`DoneOnlyWalk.lean`), whose only maker of done tasks is the settle's finish, through its gate
(`KeepsDone.finishPass`), and whose only writer of a passed head (`passAttested`) is a move of a task that no gate of
the walk made done: the reference's own task in rule 17 and the reviewer's round (`Reached`), the task an own pull
request's event names, which stands at its implementation step, and the settle's move of a task that runs. A report
reaches its move through `C5Reach.ReachAt` (`C5Reach.lean`).
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open DoneOnly

namespace DoneOnly

/-- `x` keeps the step's input `s`'s plan and task shapes, and holds no task done that `s` does not hold done, but
where it merges or the plan does not attest: what a step writes before it makes any task done. -/
def NoNew (s : State) (x : Stepping) : Prop :=
  (s.tasks.map (·.id)).Nodup ∧ x.s.attests = s.attests ∧ x.s.tasks.map shape = s.tasks.map shape ∧
    ∀ i, (x.s.tasks.getD i default).state = TaskDone →
      (s.tasks.getD i default).state = TaskDone ∨ merges (x.s.tasks.getD i default) = true ∨ s.attests = false

/-- What the statement reads of a step's stepping `x` from its input `s`: `s`'s plan and shapes, and each task done
in `x` that is not done in `s` merges, or the plan does not attest, or holds in `x` what the gate of the settle gives a
task it makes done (`GateDone`). -/
def DoneSince (s : State) (x : Stepping) : Prop :=
  x.s.attests = s.attests ∧ x.s.tasks.map shape = s.tasks.map shape ∧
    ∀ i, (x.s.tasks.getD i default).state = TaskDone →
      (s.tasks.getD i default).state = TaskDone ∨ merges (x.s.tasks.getD i default) = true ∨ s.attests = false ∨
        GateDone x.s (x.s.tasks.getD i default)

theorem NoNew.refl {s : State} (hN : (s.tasks.map (·.id)).Nodup) (E : List Effect) (t : Core.Time) :
    NoNew s { s, effects := E, «at» := t } :=
  ⟨hN, rfl, rfl, fun _ hd => Or.inl hd⟩

theorem NoNew.same {s : State} {x y : Stepping} (h : NoNew s x) (ht : y.s.tasks = x.s.tasks)
    (hat : y.s.attests = x.s.attests) : NoNew s y :=
  ⟨h.1, hat.trans h.2.1, by rw [ht]; exact h.2.2.1, fun i hd => by rw [ht] at hd ⊢; exact h.2.2.2 i hd⟩

theorem NoNew.put {s : State} {x y : Stepping} {i : Nat} {T : Task} (h : NoNew s x)
    (ht : y.s.tasks = putTask x.s.tasks i T) (hat : y.s.attests = x.s.attests)
    (hsh : shape T = shape (x.s.tasks.getD i default)) (hst : T.state = (x.s.tasks.getD i default).state) :
    NoNew s y := by
  refine ⟨h.1, hat.trans h.2.1, ?_, fun j hd => ?_⟩
  · rw [ht, putTask, ← h.2.2.1]
    refine List.ext_getElem (by simp) fun j h1 h2 => ?_
    simp only [List.getElem_map, List.getElem_set]
    split
    · rename_i hij
      subst hij
      have := hsh
      simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem (by simpa using h1), Option.getD_some]
        at this
      exact this
    · rfl
  · rw [ht, putTask] at hd ⊢
    by_cases hij : i = j
    · subst hij
      by_cases hi : i < x.s.tasks.length
      · have e : (x.s.tasks.set i T).getD i default = T := by
          rw [List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]
        rw [e] at hd ⊢
        rcases h.2.2.2 i (hst ▸ hd) with h1 | h1 | h1
        · exact Or.inl h1
        · exact Or.inr (Or.inl ((merges_shape hsh).trans h1))
        · exact Or.inr (Or.inr h1)
      · rw [List.set_eq_of_length_le (by omega)] at hd ⊢
        exact h.2.2.2 i hd
    · have e : (x.s.tasks.set i T).getD j default = x.s.tasks.getD j default := by
        rw [List.getD_eq_getElem?_getD, List.getElem?_set_ne hij, ← List.getD_eq_getElem?_getD]
      rw [e] at hd ⊢
      exact h.2.2.2 j hd

theorem NoNew.doneSince {s : State} {x : Stepping} (h : NoNew s x) : DoneSince s x := by
  refine ⟨h.2.1, h.2.2.1, fun i hd => ?_⟩
  rcases h.2.2.2 i hd with h1 | h1 | h1
  · exact Or.inl h1
  · exact Or.inr (Or.inl h1)
  · exact Or.inr (Or.inr (Or.inl h1))

/-- The stepping a step writes before it makes any task done is a reference for the walk. -/
theorem NoNew.toKeeps {s : State} {x : Stepping} (h : NoNew s x) : KeepsDone x x :=
  KeepsDone.refl x (by rw [ids_of_shape h.2.2.1]; exact h.1)

/-- A stepping the walk reached from one that makes no task done that does not merge holds what the statement reads:
its done tasks are the reference's, merge, or were made done by the gate (`GateDone`). -/
theorem NoNew.keeps {s : State} {x y : Stepping} (h : NoNew s x) (hk : KeepsDone x y) : DoneSince s y := by
  have hsh : y.s.tasks.map shape = s.tasks.map shape := hk.shapes.trans h.2.2.1
  refine ⟨hk.2.1.trans h.2.1, hsh, fun i hd => ?_⟩
  have hyx : shape (y.s.tasks.getD i default) = shape (x.s.tasks.getD i default) := getD_shape hk.shapes i
  rcases (hk.task i).2 hd with h1 | h1 | h1 | h1
  · rcases h.2.2.2 i h1 with h2 | h2 | h2
    · exact Or.inl h2
    · exact Or.inr (Or.inl ((merges_shape hyx).trans h2))
    · exact Or.inr (Or.inr (Or.inl h2))
  · exact Or.inr (Or.inl h1)
  · exact Or.inr (Or.inr (Or.inl (h.2.1.symm.trans h1)))
  · exact Or.inr (Or.inr (Or.inr (gateDone_congr hk.2.1.symm hk.shapes.symm hk.2.2.1.symm h1 rfl rfl)))

/-- What a step reaches before the settle: a stepping the walk reached from one that makes no task done that does not
merge. -/
def Reached (s : State) (st : Stepping) : Prop := ∃ a, NoNew s a ∧ KeepsDone a st

theorem NoNew.reached {s : State} {x : Stepping} (h : NoNew s x) : Reached s x := ⟨x, h, h.toKeeps⟩

end DoneOnly

/-! ## What a step writes before it makes a task done -/

theorem joinedOf_ok (u : Task) (r : Report) : shape (joinedOf u r) = shape u ∧ (joinedOf u r).state = u.state := by
  unfold joinedOf
  refine forIn_inv (fun t : Task => shape t = shape u ∧ t.state = u.state) ⟨rfl, rfl⟩ ?_
  intro a _ b hb
  dsimp only
  split
  · exact hb
  · exact hb

theorem NoNew.keepAttestations {s : State} {x : Stepping} {ti : Nat} {r : Report} {kept : List Attestation}
    (h : NoNew s x) : NoNew s (keepAttestations x ti r kept) := by
  have hE := keepEvidence_only x kept
  have hA : (keepEvidence x kept).s.attests = x.s.attests := by
    have := keepAttestations_attests x ti r kept
    rw [keepAttestations_eq] at this
    split at this
    · exact this
    · exact this
  have hK : NoNew s (keepEvidence x kept) := NoNew.same h hE.1 hA
  rw [keepAttestations_eq]
  split
  · exact hK
  · obtain ⟨hsh, hst⟩ := joinedOf_ok ((keepEvidence x kept).s.tasks.getD ti default) r
    exact NoNew.put hK rfl rfl hsh hst

theorem pre_noNew {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hN : (s.tasks.map (·.id)).Nodup)
    (h : C5Reach.Pre s t r st) : NoNew s st := by
  induction h with
  | base row h =>
    subst h
    unfold takenWith
    rw [closeOwed_eq]
    exact NoNew.same (NoNew.refl hN [] t) rfl rfl
  | keep _ _ _ ih => exact NoNew.keepAttestations ih
  | merger _ _ ih =>
    unfold mergerCompleted
    dsimp only
    rw [emit_eq]
    exact NoNew.same ih rfl rfl
  | plain f hq hp ih =>
    rw [emit_eq]
    exact NoNew.same ih rfl rfl
  | rows rows hp ih => exact NoNew.same ih rfl rfl
  | lateReview ti entry c row hp ih =>
    rename_i st
    obtain ⟨L, hL⟩ := tellLateReview_state st ti entry c row
    exact NoNew.same ih (by rw [hL]) (by rw [hL])
  | pullRequest T commit pr hp ih =>
    unfold tellPullRequestAtAnotherHead
    rw [emit_eq]
    exact NoNew.same ih rfl rfl
  | ite _ _ iha ihb =>
    split
    · exact iha
    · exact ihb

/-- A reviewer's round `rr` (`applyRound`): its approval or rejection writes evidence before any task is made done,
then the move (of the round's own task, the reference's) or the return keeps `KeepsDone` from there; a stuck round
writes no task. -/
theorem applyRound_reached {s : State} {x : Stepping} {ti : Nat} {row : Row} {before rr : Round}
    {c : Handoff} {n : Notice} {w : StepRecord} (h : NoNew s x) (hti : ti < x.s.tasks.length) :
    Reached s (applyRound x ti row before rr c n w) := by
  have hx : KeepsDone x x := NoNew.toKeeps h
  unfold Workflow.applyRound
  dsimp only
  obtain ⟨⟨-, heR⟩, -⟩ := rejectedAttestation_shape x (x.s.tasks.getD ti default) row
  obtain ⟨⟨-, heA⟩, -⟩ := approveAttestation_shape x (x.s.tasks.getD ti default) row
  have htR : (rejectedAttestation x (x.s.tasks.getD ti default) row).2.s.tasks = x.s.tasks := by rw [heR]
  have hR : NoNew s (rejectedAttestation x (x.s.tasks.getD ti default) row).2 := NoNew.same h htR (by rw [heR])
  have hA : NoNew s (approveAttestation x (x.s.tasks.getD ti default) row).2 :=
    NoNew.same h (by rw [heA]) (by rw [heA])
  have hti' : ti < (rejectedAttestation x (x.s.tasks.getD ti default) row).2.s.tasks.length := by
    rw [htR]; exact hti
  generalize rejectedAttestation x (x.s.tasks.getD ti default) row = R at hR hti' ⊢
  generalize approveAttestation x (x.s.tasks.getD ti default) row = P at hA ⊢
  have hO : ∀ {y : Stepping}, NoNew s y → Reached s (openRound y ti w) := fun hy =>
    (NoNew.same hy (openRound_tasks _ _ _) (by obtain ⟨last, he⟩ := openRound_state _ ti w; rw [he])).reached
  by_cases c1 : (rr.outcome == RoundOutcome.roundRejected) = true
  · rw [ite_eq_left c1]
    by_cases c2 : (!R.1) = true
    · rw [ite_eq_left c2]
      obtain ⟨⟨told, last, hs⟩, -, -⟩ := tellRejection_shape R.2 (x.s.tasks.getD ti default) row rr.other
      exact hO (NoNew.same hR (by simp only [Id.run_pure, hs]) (by simp only [Id.run_pure, hs]))
    · rw [ite_eq_right c2]; exact ⟨_, hR, KeepsDone.returnWork hR.toKeeps hti' (DoneBefore.self _ _)⟩
  · rw [ite_eq_right c1]
    by_cases c3 : (rr.outcome == RoundOutcome.roundApproved) = true
    · rw [ite_eq_left c3]
      by_cases c4 : (!P.1) = true
      · rw [ite_eq_left c4]; exact hO hA
      · rw [ite_eq_right c4]; exact ⟨_, hA, KeepsDone.moveOn hA.toKeeps (DoneBefore.self _ _)⟩
    · rw [ite_eq_right c3]
      refine ⟨x, h, ?_⟩
      repeat' first
        | exact KeepsDone.openRound (KeepsDone.tellStuckMergeState hx)
        | exact KeepsDone.openRound (KeepsDone.stuckRound hx)
        | exact KeepsDone.openRound hx
        | kd_step

/-- A reviewer's completion settles its round (`settleRound`, `applyRound` of the round `reviewRound` reads). -/
theorem settleRound_reached {s : State} {x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (h : NoNew s x) (hti : ti < x.s.tasks.length) :
    Reached s (settleRound x ti row before at' c n w) := by
  unfold Workflow.settleRound
  exact applyRound_reached h hti

/-- An existing pull request's event settles the completed review of its current head
(`settleReportedPullRequestReview`, `workflow/review.go:388-409`): the round's evidence is written before any task is
made done (`applyRound_reached`), then the move's time is written and the attestations settled. -/
theorem reached_settleReportedPullRequestReview {s : State} {x : Stepping} {ti : Nat} (h : NoNew s x)
    (hti : ti < x.s.tasks.length) : Reached s (settleReportedPullRequestReview x ti) := by
  have hA : ∀ (row : Row) (r : Round) (c : Handoff) (n : Notice) (w : StepRecord),
      Reached s (settleAttestations (applyRound x ti row r r c n w)) := fun row r c n w => by
    obtain ⟨b, hb, hk⟩ := applyRound_reached (row := row) (before := r) (rr := r) (c := c) (n := n) (w := w) h hti
    exact ⟨b, hb, KeepsDone.settleAttestations hk⟩
  have hM : ∀ (row : Row) (r : Round) (c : Handoff) (n : Notice) (w : StepRecord) (t' : Core.Time),
      Reached s (settleAttestations { applyRound x ti row r r c n w with s.movedAt := t' }) :=
    fun row r c n w t' => by
      obtain ⟨b, hb, hk⟩ := applyRound_reached (row := row) (before := r) (rr := r) (c := c) (n := n) (w := w) h hti
      exact ⟨b, hb, KeepsDone.settleAttestations (KeepsDone.mk hk rfl rfl rfl)⟩
  ok_unfold [Workflow.settleReportedPullRequestReview]
  repeat' split
  all_goals first
    | exact h.reached
    | exact hA _ _ _ _ _
    | exact hM _ _ _ _ _ _

/-- A taken report's stepping before the settle: what rule 17 writes, then at most one move of its own task, the
reference's own task. -/
theorem reachAt_reached {s : State} {t : Core.Time} {r : Report} {st : Stepping}
    (hN : (s.tasks.map (·.id)).Nodup) (hti : Case.index s r < s.tasks.length) (h : C5Reach.ReachAt s t r st) :
    Reached s st := by
  induction h with
  | pre hp => exact (pre_noNew hN hp).reached
  | moveOn c n w hp =>
    have hP := pre_noNew hN hp
    exact ⟨_, hP, KeepsDone.moveOn hP.toKeeps (DoneBefore.self _ _)⟩
  | returnWork c reason n w hp =>
    have hP := pre_noNew hN hp
    exact ⟨_, hP, KeepsDone.returnWork hP.toKeeps (by rw [length_of_shape hP.2.2.1]; exact hti)
      (DoneBefore.self _ _)⟩
  | settleRound row before at' c n w hp =>
    have hP := pre_noNew hN hp
    exact settleRound_reached hP (by rw [length_of_shape hP.2.2.1]; exact hti)
  | plain f hq hr ih =>
    obtain ⟨a, ha, hk⟩ := ih
    exact ⟨a, ha, KeepsDone.emit hk⟩
  | ite _ _ iha ihb =>
    split
    · exact iha
    · exact ihb

/-! ## The events -/

/-- What the statement reads of a step's output: a stepping whose state it is, `DoneSince` from the input. -/
def DoneOut (s : State) (out : State × List Effect) : Prop := ∃ x : Stepping, out.1 = x.s ∧ DoneSince s x

theorem doneOut_same {s : State} (hN : (s.tasks.map (·.id)).Nodup) (E : List Effect) : DoneOut s (s, E) :=
  ⟨{ s, effects := E, «at» := 0 }, rfl, (NoNew.refl hN E 0).doneSince⟩

theorem doneOut_of {s : State} {X : Stepping} (h : DoneSince s X) : DoneOut s (X.s, X.effects) := ⟨X, rfl, h⟩

theorem doneOut_keeps {s : State} {a X : Stepping} (ha : NoNew s a) (h : KeepsDone a X) :
    DoneOut s (X.s, X.effects) :=
  doneOut_of (ha.keeps h)

theorem doneOut_reached {s : State} {X : Stepping} (h : Reached s X) : DoneOut s (X.s, X.effects) := by
  obtain ⟨a, ha, hk⟩ := h
  exact doneOut_keeps ha hk

theorem doneOut_refuse {s : State} {a X : Stepping} {status : Int64} {code w : String} {unspent : Bool}
    (ha : NoNew s a) (h : KeepsDone a X) : DoneOut s (refuse X status code w unspent) :=
  doneOut_keeps ha (KeepsDone.emit
    (f := { (default : Effect) with kind := EffectRefuse, refuse := { status, code, words := w, unspent } }) h)

theorem doneOut_refuseSpent {s : State} {a X : Stepping} {r : Report} {code w : String} (ha : NoNew s a)
    (h : KeepsDone a X) : DoneOut s (refuseSpent X r code w) :=
  doneOut_refuse ha (KeepsDone.spend h)

theorem doneOut_report (s : State) (t : Core.Time) (r : Report) (hN : (s.tasks.map (·.id)).Nodup) :
    DoneOut s (report s t r) := by
  have ha : NoNew s { s, effects := [], «at» := t } := NoNew.refl hN [] t
  have hk : KeepsDone { s, effects := [], «at» := t } { s, effects := [], «at» := t } := ha.toKeeps
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]
    exact doneOut_refuse ha hk
  · rw [report_noRun h]
    obtain ⟨code, w, h1⟩ :=
      servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [h1]
    exact doneOut_refuse ha hk
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw]
    exact doneOut_refuseSpent ha hk
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw]
    exact doneOut_refuseSpent ha hk
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]
    exact doneOut_refuse ha hk
  · obtain ⟨w, hw⟩ := report_superseded (t := t) h
    rw [hw]
    exact doneOut_refuse ha hk
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]
    exact doneOut_refuse ha hk
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]
    exact doneOut_refuse ha (kd_ite (kd_ite (KeepsDone.emit hk) (KeepsDone.owe hk)) hk)
  · obtain ⟨w, hw⟩ := report_stalePlace (t := t) h
    rw [hw]
    exact doneOut_refuse ha hk
  · rcases report_later (t := t) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]
      exact doneOut_refuseSpent ha hk
    · rw [hw]
      exact doneOut_refuse ha hk
  · obtain ⟨st, hR, hout⟩ := C5Reach.report_takenAt (t := t) h
    have hti : Case.index s r < s.tasks.length :=
      (taskIndex_found_proof (OfTask.bools h.1.1.1).2.1).1
    rw [hout]
    obtain ⟨a, ha, hk⟩ := reachAt_reached hN hti hR
    exact doneOut_of (ha.keeps (KeepsDone.settleAttestations hk))

/-- An own pull request's event moves at most the task it names, from the walk's reference itself (its tasks are the
input's), so the move is of a task no gate of the walk made done (`DoneBefore`); where that task's work is the pull
request, the event settles its reported review (`reached_settleReportedPullRequestReview`). -/
theorem doneOut_pullRequestEvent (s : State) (t : Core.Time) (p : PullRequestEvent)
    (hN : (s.tasks.map (·.id)).Nodup) : DoneOut s (pullRequestEvent s t p) := by
  have ha : NoNew s { s := { s with pullRequest := p.pullRequest }, effects := [], «at» := t } :=
    NoNew.same (NoNew.refl hN [] t) rfl rfl
  unfold pullRequestEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind]
  repeat' split
  all_goals first
    | exact doneOut_same hN []
    | exact ⟨_, rfl, ha.doneSince⟩
    | (refine doneOut_reached (reached_settleReportedPullRequestReview ha ?_)
       exact (C5Frames.taskIndex_found (l := s.tasks) (id := p.task) (by simp_all)).1)
    | (refine doneOut_keeps (a := { s := { s with pullRequest := p.pullRequest }, effects := [], «at» := t }) ha ?_
       repeat' kd_step
       all_goals first
         | exact fun hd => Or.inl hd
         | exact (C5Frames.taskIndex_found (l := s.tasks) (id := p.task) (by simp_all)).1)

theorem doneOut_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hN : (s.tasks.map (·.id)).Nodup) : DoneOut s (agentAvailable s at_ g point) := by
  unfold agentAvailable
  split
  · exact doneOut_same hN []
  · simp only [Id.run_bind, id_bind, id_pure, id_run]
    repeat' split
    all_goals first
      | exact doneOut_same hN []
      | (refine doneOut_keeps (a := { s, effects := [], «at» := at_ }) (NoNew.refl hN [] at_) ?_
         repeat' kd_step)

/-- An `AwaitAgent` changes nothing, owes its start at once (`enterReady`), or holds it in a wait (`waitAgent`): S2's
three answers (`AwaitAgentRepeat.awaitAgent_cases`), none of which makes a task done. -/
theorem doneOut_awaitAgent (s : State) (t : Core.Time) (start : Owe) (hN : (s.tasks.map (·.id)).Nodup) :
    DoneOut s (awaitAgent s t start) := by
  have hE : ∀ ti, taskIndex s.tasks start.task = (ti, true) →
      EnterOK { s, effects := [], «at» := t } (s.tasks.getD ti default) := fun ti hti => by
    have h := EnterOK.fresh_ref (E := []) (t := t) hN start.task
    rwa [hti] at h
  rcases AwaitAgentRepeat.awaitAgent_cases s t start with h | ⟨ti, stp, hT, -, -, h⟩ | ⟨ti, stp, since, hT, -, h⟩ <;>
    rw [h]
  · exact doneOut_same hN []
  · exact doneOut_keeps (NoNew.refl hN [] t) (KeepsDone.enterReady (KeepsDone.refl _ hN) (hE ti hT.1))
  · exact doneOut_keeps (NoNew.refl hN [] t) (KeepsDone.waitAgent
      (KeepsDone.forgetRunningAgent (KeepsDone.mootOwed (KeepsDone.refl _ hN))) (hE ti hT.1))

theorem KeepsDone.moveBack {a x : Stepping} {ti : Nat} {target : Int64} {reason : String} {n : Notice}
    {w : StepRecord} (h : KeepsDone a x) (hti : ti < x.s.tasks.length) :
    KeepsDone a (moveBack x ti target reason n w) := by
  ok_unfold [Workflow.moveBack]
  repeat' kd_step
  all_goals exact EnterOK.congr (KeepsDone.fresh_at h hti) rfl rfl rfl

/-- A move back makes no task done: its refusal writes none, and its move enters the task at an earlier place. -/
theorem doneOut_backward (s : State) (t : Core.Time) (b : Backward) (hN : (s.tasks.map (·.id)).Nodup) :
    DoneOut s (backward s t b) := by
  have ha : NoNew s { s, effects := [], «at» := t } := NoNew.refl hN [] t
  have hk : KeepsDone { s, effects := [], «at» := t } { s, effects := [], «at» := t } := ha.toKeeps
  unfold backward
  split
  · exact doneOut_refuse ha hk
  · rename_i ti target hj
    have hti := (S6Judge.backwardJudge_applied hj).index
    refine doneOut_keeps ha ?_
    unfold applyBackward
    dsimp only
    refine kd_ite ?_ (KeepsDone.emit ?_) <;> refine KeepsDone.moveBack ?_ ?_ <;> split
    all_goals first
      | exact KeepsDone.emit (KeepsDone.mk hk rfl rfl rfl)
      | exact KeepsDone.mk hk rfl rfl rfl
      | (rw [emit_eq]; exact hti)
      | exact hti
  · unfold tellMergeReturn
    dsimp only
    split <;> exact doneOut_keeps ha (KeepsDone.emit (KeepsDone.emit hk))

/-- A lost worker's point (`keepLost`) writes the lost workers alone. -/
theorem KeepsDone.keepLost {a x : Stepping} {l : Option LostWorker} (h : KeepsDone a x) :
    KeepsDone a (keepLost x l) := by
  obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq x l
  rw [hk]
  exact KeepsDone.mk h rfl rfl rfl

/-- What a retry's or a lost worker's decision does makes no task done: a start held again sets only its task's
wait, a start held for the children writes its task awaiting them, a step entered enters a running task as a move's
entry does, and an owe, a re-send or the notice of a stop writes no task. -/
theorem doneOut_restartOut (s : State) (t : Core.Time) (j : Restart) (hN : (s.tasks.map (·.id)).Nodup)
    (hrh : ∀ ti start since, j = .rehold ti start since → ti < s.tasks.length)
    (hen : ∀ ti fresh reason, j = .enter ti fresh reason → ti < s.tasks.length) :
    DoneOut s (restartOut s t j) := by
  have ha : NoNew s { s, effects := [], «at» := t } := NoNew.refl hN [] t
  have hk : KeepsDone { s, effects := [], «at» := t } { s, effects := [], «at» := t } := ha.toKeeps
  cases j with
  | refused status code words => exact doneOut_refuse ha hk
  | nothing => exact doneOut_same hN []
  | rehold ti start since =>
    have hE : EnterOK { s, effects := [], «at» := t } (s.tasks.getD ti default) :=
      KeepsDone.fresh_at hk (hrh ti start since rfl)
    exact doneOut_keeps ha (KeepsDone.waitAgent (KeepsDone.forgetRunningAgent (KeepsDone.mootOwed hk)) hE)
  | reowe o lost =>
    rw [S6Judge.restartOut_reowe_eq]
    exact doneOut_keeps ha (KeepsDone.owe (KeepsDone.keepLost hk))
  | resend o => exact doneOut_keeps ha (KeepsDone.emit hk)
  | enter ti fresh reason =>
    have hE : EnterOK { s, effects := [], «at» := t } (s.tasks.getD ti default) :=
      KeepsDone.fresh_at hk (hen ti fresh reason rfl)
    rw [S6Judge.restartOut_enter_eq]
    exact doneOut_keeps ha (KeepsDone.enter hk hE)
  | stopped o lost limit =>
    rw [S6Judge.restartOut_stopped_eq]
    exact doneOut_keeps ha (KeepsDone.emit (KeepsDone.keepLost hk))
  | awaitChildren ti reason =>
    rw [S6Judge.restartOut_awaitChildren_eq]
    exact doneOut_keeps ha (KeepsDone.awaitChildren hk (hk.task ti))

/-- Every step of the copy, from a state with distinct task ids, writes what `DoneSince` reads. -/
theorem step_doneOut (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup) : DoneOut s (step s e) := by
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · simp only [h1, ↓reduceIte]
    exact doneOut_report _ _ _ hN
  by_cases h2 : (e.kind == EventDelivered) = true
  · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]
    exact doneOut_keeps (NoNew.refl hN [] 0) (KeepsDone.closeOwed (KeepsDone.refl _ hN))
  by_cases h3 : (e.kind == EventPullRequest) = true
  · simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]
    exact doneOut_pullRequestEvent _ _ _ hN
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte]
    exact doneOut_agentAvailable _ _ _ _ hN
  by_cases h7 : (e.kind == EventAwaitAgent) = true
  · simp only [h1, h2, h3, h4, h7, Bool.false_eq_true, ↓reduceIte]
    exact doneOut_awaitAgent _ _ _ hN
  by_cases h8 : (e.kind == EventSettle) = true
  · simp only [h1, h2, h3, h4, h7, h8, Bool.false_eq_true, ↓reduceIte]
    unfold settle
    exact doneOut_keeps (NoNew.refl hN [] _) (KeepsDone.returnLacking (KeepsDone.joinCarried
      (KeepsDone.releaseHeldRetro (KeepsDone.endOverRuns (KeepsDone.settleAttestations
        (KeepsDone.releaseVerifying (KeepsDone.refl _ hN)))))))
  by_cases h9 : (e.kind == EventSettleStart) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]
    unfold settleStart
    exact doneOut_keeps (NoNew.refl hN [] _) (KeepsDone.endOverRuns (KeepsDone.refl _ hN))
  by_cases h6 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact doneOut_agentAvailable _ _ _ _ hN
  by_cases h10 : (e.kind == EventBackward) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, Bool.false_eq_true, ↓reduceIte]
    exact doneOut_backward _ _ _ hN
  by_cases h11 : (e.kind == EventRetry) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, Bool.false_eq_true, ↓reduceIte]
    exact doneOut_restartOut _ _ _ hN (fun _ _ _ hj => (S6Judge.retryJudge_rehold hj).index)
      (fun _ _ _ hj => (S6Judge.retryJudge_enter hj).index)
  by_cases h12 : (e.kind == EventWorkerLost) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, Bool.false_eq_true, ↓reduceIte]
    exact doneOut_restartOut _ _ _ hN
      (fun _ _ _ hj => by exact absurd hj (S6Judge.workerLostJudge_ne_rehold _ _ _ _ _ _))
      (fun _ _ _ hj => by exact absurd hj (S6Judge.workerLostJudge_ne_enter _ _ _ _ _ _))
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, Bool.false_eq_true, ↓reduceIte]
    exact doneOut_same hN []

/-! ## The statement -/

/-- Over every event, from every state with distinct task ids on a plan that attests: a task the step leaves done,
that does not merge and that the input does not hold done, holds, where it is ordinary work, a pass from every attester
that reads it, in the output's evidence, at its passed head in the output and read at a head of the attester's
(`AttestedByAll`, the passes the gate of the settle reads). Where its work is an existing pull request
(`Task.pullRequestWork`), its work is on main, or its pull request's head is its nonempty passed head and each of its
own attesting steps holds a current pass there (`OwnDone`, as Go's gate reads it, `workflow/attest.go:1218-1227`). So a
revoked input (or any task) is done again only as the settle of the attestations makes it done. -/
def DoneOnlyThroughAttestation (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), (s.tasks.map (·.id)).Nodup → s.attests = true →
    ∀ T ∈ (stepFn s e).1.tasks, T.state = TaskDone → merges T = false →
      (∀ U ∈ s.tasks, U.id = T.id → U.state ≠ TaskDone) →
        if T.pullRequestWork then OwnDone (stepFn s e).1 T else AttestedByAll (stepFn s e).1 T.id

/-- The copy's `step` makes a task done only through the settle of the attestations. -/
theorem done_only_through_attestation : DoneOnlyThroughAttestation step := by
  intro s e hN ha T hT hd hm hU
  obtain ⟨x, hx, hD⟩ := step_doneOut s e hN
  rw [hx] at hT ⊢
  obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem hT
  have hgi : x.s.tasks.getD i default = x.s.tasks[i] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
  have hlen : i < s.tasks.length := by rw [← length_of_shape hD.2.1]; exact hi
  have hsi : s.tasks.getD i default = s.tasks[i] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hlen, Option.getD_some]
  have hsh := getD_shape hD.2.1 i
  rw [hgi, hsi] at hsh
  rcases hD.2.2 i (by rw [hgi]; exact hd) with h1 | h1 | h1 | h1
  · rw [hsi] at h1
    exact absurd h1 (hU s.tasks[i] (List.getElem_mem hlen) (shape_eq hsh).1.symm)
  · rw [hgi] at h1
    exact absurd h1 (by rw [hm]; decide)
  · rw [ha] at h1
    exact absurd h1 (by decide)
  · have hNx : (x.s.tasks.map (·.id)).Nodup := by rw [ids_of_shape hD.2.1]; exact hN
    rw [hgi] at h1
    unfold GateDone at h1
    by_cases hf : x.s.tasks[i].pullRequestWork = true
    · rw [if_pos hf] at h1 ⊢
      exact h1
    · rw [if_neg hf] at h1 ⊢
      rw [attestedByAll_iff, ← hgi, taskOf_at hNx hi, hgi]
      exact h1

/-- The statement's case occurs: a settle makes done a passed task, which does not merge, whose attestation is
complete (`SettleAttest.completeCase`). -/
theorem done_only_through_attestation_coverage :
    (SettleAttest.completeCase.s.tasks.map (·.id)).Nodup ∧ SettleAttest.completeCase.s.attests = true ∧
    (SettleAttest.completeCase.s.tasks.getD 0 default).state = TaskPassed ∧
    ((step SettleAttest.completeCase.s (NewSettle 300)).1.tasks.getD 0 default).state = TaskDone ∧
    merges ((step SettleAttest.completeCase.s (NewSettle 300)).1.tasks.getD 0 default) = false := by
  decide +kernel

namespace DoneOnly

/-- A review step that attests. -/
def attestingReview : LineStep := { (default : LineStep) with phase := Reviewing, role := Reviewer, attests := true }

/-- An existing pull request on main (`pullState` merged), passed, that does not merge; its one review step attests and
holds no pass. -/
def prOnMainTask : Task :=
  { (default : Task) with
    id := "pr", line := [attestingReview], state := TaskPassed, «at» := 1, pullRequestWork := true,
    pullState := PullRequestMerged, pullHead := "h2", passedHead := "h2" }

def prOnMainCase : State := { (default : State) with attests := true, tasks := [prOnMainTask] }

/-- The same task as ordinary work. -/
def ordinaryOnMainCase : State := { prOnMainCase with tasks := [{ prOnMainTask with pullRequestWork := false }] }

end DoneOnly

/-- The existing pull request branch's case occurs: a settle makes `prOnMainCase`'s task done on main, with no pass in
the evidence. -/
theorem done_only_through_attestation_pr_case :
    (prOnMainCase.tasks.map (·.id)).Nodup ∧ prOnMainCase.attests = true ∧
    (prOnMainCase.tasks.getD 0 default).state = TaskPassed ∧
    ((step prOnMainCase (NewSettle 300)).1.tasks.getD 0 default).state = TaskDone ∧
    merges ((step prOnMainCase (NewSettle 300)).1.tasks.getD 0 default) = false ∧
    ((step prOnMainCase (NewSettle 300)).1.tasks.getD 0 default).pullRequestWork = true ∧
    (step prOnMainCase (NewSettle 300)).1.evidence = [] := by
  decide +kernel

/-- The control: the same task as ordinary work (`pullRequestWork` false) stays passed: no read of its head stands, so
the ordinary gate stays shut. -/
theorem done_only_through_attestation_pr_control :
    ((step ordinaryOnMainCase (NewSettle 300)).1.tasks.getD 0 default).state = TaskPassed := by
  decide +kernel

/-- info: 'Workflow.done_only_through_attestation' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms done_only_through_attestation
/--
info: 'Workflow.done_only_through_attestation_coverage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms done_only_through_attestation_coverage

end Workflow
