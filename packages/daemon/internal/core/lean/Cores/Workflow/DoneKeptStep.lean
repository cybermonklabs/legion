import Cores.Workflow.DoneKeptWalk

/-!
# 7a(3) over every step and every run: on a plan that does not attest, a task is made done only past its last step

`unattested_done_past_last`: every event of the copy's `step`, from every state with distinct task ids, on a plan that
does not attest, makes a task done only where it stands past its last step (`DoneKept.UnattestedDonePastLast`). Each
event's output is a stepping the walk (`DoneKeptWalk.lean`) reaches from the input (`PastOut`): before a taken report
moves its task, rule 17 changes no task's place or state (`C5Reach.Pre.kept`), so the move's return reads its task as
the input holds it. `run_done_as_r7` is 7a(1) and 7a(3) at each step of every run.
-/

namespace Workflow

set_option linter.unusedSimpArgs false

open DoneOnly DoneKept

namespace DoneKept

/-- The input's stepping, the walk's reference. -/
abbrev ref (s : State) : Stepping := { s, effects := [], «at» := 0 }

/-- What the statement reads of a step's output: a stepping the walk reached from the input. -/
def PastOut (s : State) (out : State × List Effect) : Prop := ∃ x : Stepping, out.1 = x.s ∧ KeepsPast (ref s) x

theorem pastOut_of {s : State} {X : Stepping} (h : KeepsPast (ref s) X) : PastOut s (X.s, X.effects) := ⟨X, rfl, h⟩

theorem pastOut_same {s : State} (hN : (s.tasks.map (·.id)).Nodup) (E : List Effect) : PastOut s (s, E) :=
  ⟨{ s, effects := E, «at» := 0 }, rfl, KeepsPast.refl (ref s) hN⟩

/-- The statement, of an output the walk reached. -/
theorem pastLastAt_of {s : State} {out : State × List Effect} (h : PastOut s out) : PastLastAt s out := by
  intro ha T hT hd hU
  obtain ⟨x, hx, hk⟩ := h
  rw [hx] at hT
  obtain ⟨i, hi, rfl⟩ := List.getElem_of_mem hT
  have hgi : x.s.tasks.getD i default = x.s.tasks[i] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some]
  have hlen : i < s.tasks.length := by
    have := hk.2.2.1
    simp only [ref] at this
    omega
  have hsi : s.tasks.getD i default = s.tasks[i] := by
    rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hlen, Option.getD_some]
  obtain ⟨hsh, hT'⟩ := hk.task i
  simp only [ref, hgi, hsi] at hsh hT'
  rcases hT' hd with h1 | h1 | h1
  · exact absurd h1 (hU s.tasks[i] (List.getElem_mem hlen) (shape_eq hsh).1.symm)
  · rw [ha] at h1; exact absurd h1 (by decide)
  · exact h1

end DoneKept

open DoneKept

/-- A record whose tasks and plan are another's. -/
theorem KeepsPast.same {a x y : Stepping} (h : KeepsPast a x) (ht : y.s.tasks = x.s.tasks)
    (hat : y.s.attests = x.s.attests) : KeepsPast a y :=
  ⟨h.1, hat.trans h.2.1, by rw [ht]; exact h.2.2.1, fun i => by rw [ht]; exact h.task i⟩

/-- A reviewer's round of the task at `ti`, which stands in the list: the writers of evidence keep the tasks, then the
move, the return, or a word to the owner. -/
theorem KeepsPast.settleRound {a x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (h : KeepsPast a x) (hti : ti < x.s.tasks.length)
    (hst : (x.s.tasks.getD ti default).state = TaskDone →
      (a.s.tasks.getD ti default).state = TaskDone ∨ a.s.attests = true) :
    KeepsPast a (settleRound x ti row before at' c n w) := by
  unfold Workflow.settleRound
  dsimp only
  generalize hrr : reviewRound x.s (x.s.tasks.getD ti default) row at' = rr
  obtain ⟨⟨-, heR⟩, -⟩ := rejectedAttestation_shape x (x.s.tasks.getD ti default) row
  obtain ⟨⟨-, heA⟩, -⟩ := approveAttestation_shape x (x.s.tasks.getD ti default) row
  have htR : (rejectedAttestation x (x.s.tasks.getD ti default) row).2.s.tasks = x.s.tasks := by rw [heR]
  have hR : KeepsPast a (rejectedAttestation x (x.s.tasks.getD ti default) row).2 :=
    KeepsPast.same h htR (by rw [heR])
  have hA : KeepsPast a (approveAttestation x (x.s.tasks.getD ti default) row).2 :=
    KeepsPast.same h (by rw [heA]) (by rw [heA])
  have hstR : ((rejectedAttestation x (x.s.tasks.getD ti default) row).2.s.tasks.getD ti default).state = TaskDone →
      (a.s.tasks.getD ti default).state = TaskDone ∨ a.s.attests = true := by
    rw [htR]; exact hst
  generalize rejectedAttestation x (x.s.tasks.getD ti default) row = R at hR hstR htR ⊢
  generalize approveAttestation x (x.s.tasks.getD ti default) row = P at hA ⊢
  by_cases c1 : (rr.outcome == RoundOutcome.roundRejected) = true
  · rw [ite_eq_left c1]
    by_cases c2 : (!R.1) = true
    · rw [ite_eq_left c2]
      obtain ⟨⟨told, last, hs⟩, -, -⟩ := tellRejection_shape R.2 (x.s.tasks.getD ti default) row rr.other
      exact KeepsPast.openRound (KeepsPast.same hR (by simp only [Id.run_pure, hs]) (by simp only [Id.run_pure, hs]))
    · rw [ite_eq_right c2]; exact KeepsPast.returnWork hR (by rw [htR]; exact hti) hstR
  · rw [ite_eq_right c1]
    by_cases c3 : (rr.outcome == RoundOutcome.roundApproved) = true
    · rw [ite_eq_left c3]
      by_cases c4 : (!P.1) = true
      · rw [ite_eq_left c4]; exact KeepsPast.openRound hA
      · rw [ite_eq_right c4]; exact KeepsPast.moveOn hA
    · rw [ite_eq_right c3]
      repeat' first
        | exact KeepsPast.openRound (KeepsPast.tellStuckMergeState h)
        | exact KeepsPast.openRound (KeepsPast.stuckRound h)
        | exact KeepsPast.openRound h
        | kp_step

/-- A group's hand-off to its members (`handMembers`), each at a step place of the task at `ti`: each member's entry
keeps the walk (`KeepsPast.enterMember`, no member is a merge) and writes no task (`Rows.enterMember_tasks`). -/
theorem KeepsPast.handMembers {a : Stepping} {ti : Nat} {start : Owe} :
    ∀ (ps : List Int64) (x : Stepping), KeepsPast a x →
      (∀ p ∈ ps, isStepPlace (x.s.tasks.getD ti default) p = true) → KeepsPast a (handMembers ti start ps x)
  | [], _, h, _ => h
  | p :: ps, x, h, hsp => by
    simp only [Workflow.handMembers]
    split
    · exact KeepsPast.handMembers ps x h fun q hq => hsp q (List.mem_cons_of_mem _ hq)
    · have hm := Rows.enterMember_tasks x (x.s.tasks.getD ti default) p start.movedBack start.report start.reason
        default true start.failed (hsp p List.mem_cons_self) (fresh := start.fresh)
      refine KeepsPast.handMembers ps _
        (KeepsPast.enterMember h (isStepPlace_eq_true (hsp p List.mem_cons_self)).2.2) ?_
      rw [hm]
      exact fun q hq => hsp q (List.mem_cons_of_mem _ hq)

private theorem KeepsPast.clearOwedHandOffWait {a x : Stepping} {ti from_ : Nat}
    (h : KeepsPast a x) : KeepsPast a (clearOwedHandOffWait x ti from_) := by
  unfold Workflow.clearOwedHandOffWait
  dsimp only
  split
  · exact KeepsPast.put h rfl rfl (TaskPast.congr (h.task ti) rfl rfl rfl)
  · exact h

private theorem KeepsPast.startMemberWait {a x : Stepping} {ti i : Nat} (h : KeepsPast a x)
    (hs : memberStanding (x.s.tasks.getD ti default) (x.s.agentWaiters.getD i default).place = true) :
    KeepsPast a (startMemberWait x ti i) := by
  obtain ⟨-, -, hg, hp⟩ := C5Frames.memberStanding_parts hs
  have hn := (isStepPlace_eq_true (mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hp)).2.2
  unfold Workflow.startMemberWait
  exact KeepsPast.mk (KeepsPast.enterReady_step
    (KeepsPast.mk (KeepsPast.removeAgentWait (KeepsPast.emit h)) rfl rfl) hn) rfl rfl

/-- A group's hand-off (`handGroup`) of a task that stands at a step place: its members' entries. -/
theorem KeepsPast.handGroup {a x : Stepping} {ti : Nat} {start : Owe} (h : KeepsPast a x)
    (hsp : isStepPlace (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» = true) :
    KeepsPast a (handGroup x ti start) := by
  let T := x.s.tasks.getD ti default
  let Y := handGroupPreflight x T (groupOf T)
  have hY : KeepsPast a Y := by
    unfold Y Workflow.handGroupPreflight
    dsimp only
    split
    · exact KeepsPast.mootOwed (KeepsPast.endOverRuns h)
    · exact KeepsPast.endOverRuns h
  have hline : (Y.s.tasks.getD ti default).line = T.line :=
    (shape_eq ((hY.task ti).1.trans (h.task ti).1.symm)).2.2
  have key : ∀ (start' : Owe) (cy : List GroupReport),
      KeepsPast a (handMembers ti start' (groupOf T) { Y with carry := cy }) := by
    intro _ _
    refine KeepsPast.handMembers _ _ (KeepsPast.mk hY rfl rfl) fun p hp => ?_
    exact (isStepPlace_congr hline p).trans (mem_groupOf_isStepPlace hsp hp)
  unfold Workflow.handGroup
  dsimp only
  exact KeepsPast.clearOwedHandOffWait (KeepsPast.mk (key _ _) rfl rfl)

/-- A lost worker's point (`keepLost`) writes the lost workers alone. -/
theorem KeepsPast.keepLost {a x : Stepping} {l : Option LostWorker} (h : KeepsPast a x) :
    KeepsPast a (keepLost x l) := by
  obtain ⟨lw, hk⟩ := S6Judge.keepLost_eq x l
  rw [hk]
  exact KeepsPast.mk h rfl rfl

namespace DoneKept

/-- Each task's place and state of a stepping whose `Places` are the input's. -/
theorem state_of_places {a b : List Task} (h : C5Reach.Places a = C5Reach.Places b) (i : Nat) :
    (a.getD i default).state = (b.getD i default).state := by
  have h1 := congrArg (fun l => l[i]?) h
  simp only [C5Reach.Places, List.getElem?_map] at h1
  rw [List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD]
  cases ha : a[i]? <;> cases hb : b[i]? <;> simp_all

/-- Rule 17 before a taken report moves its task: the walk from the input reaches it, each task in the input's
state. -/
theorem pre_past {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hN : (s.tasks.map (·.id)).Nodup)
    (h : C5Reach.Pre s t r st) :
    KeepsPast (ref s) st ∧ ∀ i, (st.s.tasks.getD i default).state = (s.tasks.getD i default).state := by
  have hn := pre_noNew hN h
  have hk := C5Reach.Pre.kept h
  have hs : ∀ i, (st.s.tasks.getD i default).state = (s.tasks.getD i default).state := state_of_places hk.1
  exact ⟨⟨hN, hn.2.1, length_of_shape hn.2.2.1, fun i => ⟨getD_shape hn.2.2.1 i, fun hd => Or.inl ((hs i) ▸ hd)⟩⟩,
    hs⟩

/-- A taken report's stepping before the settle: what rule 17 writes, then at most one move of its own task, which
stands in the list. -/
theorem reachAt_past {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hN : (s.tasks.map (·.id)).Nodup)
    (hlt : Case.index s r < s.tasks.length) (h : C5Reach.ReachAt s t r st) : KeepsPast (ref s) st := by
  induction h with
  | pre hp => exact (pre_past hN hp).1
  | moveOn c n w hp => exact KeepsPast.moveOn (pre_past hN hp).1
  | returnWork c reason n w hp =>
    obtain ⟨hk, hs⟩ := pre_past hN hp
    exact KeepsPast.returnWork hk (by rw [hk.2.2.1]; exact hlt) fun hd => Or.inl ((hs _) ▸ hd)
  | settleRound row before at' c n w hp =>
    obtain ⟨hk, hs⟩ := pre_past hN hp
    exact KeepsPast.settleRound hk (by rw [hk.2.2.1]; exact hlt) fun hd => Or.inl ((hs _) ▸ hd)
  | plain f hq hr ih => exact KeepsPast.emit ih
  | ite _ _ iha ihb =>
    split
    · exact iha
    · exact ihb

/-! ## The events -/

theorem pastOut_keeps {s : State} {X : Stepping} (h : KeepsPast (ref s) X) : PastOut s (X.s, X.effects) :=
  pastOut_of h

theorem pastOut_refuse {s : State} {X : Stepping} {status : Int64} {code w : String} {unspent : Bool}
    (h : KeepsPast (ref s) X) : PastOut s (refuse X status code w unspent) :=
  pastOut_keeps (KeepsPast.emit
    (f := { (default : Effect) with kind := EffectRefuse, refuse := { status, code, words := w, unspent } }) h)

theorem pastOut_refuseSpent {s : State} {X : Stepping} {r : Report} {code w : String} (h : KeepsPast (ref s) X) :
    PastOut s (refuseSpent X r code w) :=
  pastOut_refuse (KeepsPast.spend h)

theorem pastOut_report (s : State) (t : Core.Time) (r : Report) (hN : (s.tasks.map (·.id)).Nodup) :
    PastOut s (report s t r) := by
  have hk : KeepsPast (ref s) { s, effects := [], «at» := t } := KeepsPast.refl _ hN
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [report_invalidReturnTo h]
    exact pastOut_refuse hk
  · rw [report_noRun h]
    obtain ⟨code, w, h1⟩ :=
      servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [h1]
    exact pastOut_refuse hk
  · obtain ⟨w, hw⟩ := report_stale (t := t) h
    rw [hw]
    exact pastOut_refuseSpent hk
  · obtain ⟨code, w, hw⟩ := report_noTask (t := t) h
    rw [hw]
    exact pastOut_refuseSpent hk
  · obtain ⟨w, hw⟩ := report_author (t := t) h
    rw [hw]
    exact pastOut_refuse hk
  · obtain ⟨w, hw⟩ := report_superseded (t := t) h
    rw [hw]
    exact pastOut_refuse hk
  · obtain ⟨code, w, hw⟩ := report_ahead (t := t) h
    rw [hw]
    exact pastOut_refuse hk
  · obtain ⟨w, hw⟩ := report_behind (t := t) h
    rw [hw]
    exact pastOut_refuse (kp_ite (kp_ite (KeepsPast.emit hk) (KeepsPast.owe hk)) hk)
  · obtain ⟨w, hw⟩ := report_stalePlace (t := t) h
    rw [hw]
    exact pastOut_refuse hk
  · rcases report_later (t := t) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]
      exact pastOut_refuseSpent hk
    · rw [hw]
      exact pastOut_refuse hk
  · obtain ⟨st, hR, hout⟩ := C5Reach.report_takenAt (t := t) h
    rw [hout]
    exact pastOut_of (KeepsPast.settleAttestations
      (reachAt_past hN (C5Frames.taskIndex_found (OfTask.bools h.1.1.1).2.1).1 hR))

theorem pastOut_pullRequestEvent (s : State) (t : Core.Time) (p : PullRequestEvent)
    (hN : (s.tasks.map (·.id)).Nodup) : PastOut s (pullRequestEvent s t p) := by
  have ha : KeepsPast (ref s) { s := { s with pullRequest := p.pullRequest }, effects := [], «at» := t } :=
    KeepsPast.mk (KeepsPast.refl (ref s) hN) rfl rfl
  unfold pullRequestEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind]
  repeat' split
  all_goals first
    | exact pastOut_same hN []
    | exact ⟨_, rfl, ha⟩
    | (refine pastOut_keeps (X := _) ?_
       repeat' kp_step
       all_goals exact (C5Frames.taskIndex_found (l := s.tasks) (id := p.task) (by simp_all)).1)

theorem pastOut_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint)
    (hN : (s.tasks.map (·.id)).Nodup) : PastOut s (agentAvailable s at_ g point) := by
  have ha : KeepsPast (ref s) { s, effects := [], «at» := at_ } := KeepsPast.refl _ hN
  unfold agentAvailable
  split
  · exact pastOut_same hN []
  · simp only [Id.run_bind, id_bind, id_pure, id_run]
    repeat' split
    all_goals first
      | exact pastOut_same hN []
      | (refine pastOut_keeps (X := _) ?_
         repeat' kp_step
         all_goals (refine KeepsPast.startMemberWait ?_ (by assumption); repeat' kp_step))

/-- An `AwaitAgent` changes nothing, owes its start at once (`enterReady`), holds it in a wait (`waitAgent`), or, at a
task in a group, hands it to the members the group has not started (`handGroup`): `AwaitAgentRepeat.awaitAgent_cases`.
-/
theorem pastOut_awaitAgent (s : State) (t : Core.Time) (start : Owe) (hN : (s.tasks.map (·.id)).Nodup) :
    PastOut s (awaitAgent s t start) := by
  have hE : ∀ ti, taskIndex s.tasks start.task = (ti, true) →
      EnterPast { s, effects := [], «at» := t } (s.tasks.getD ti default) := fun ti hti => by
    have h := EnterPast.fresh_ref (E := []) (t := t) hN start.task
    rwa [hti] at h
  rcases AwaitAgentRepeat.awaitAgent_cases s t start with h | ⟨ti, stp, hT, -, -, -, h⟩ |
      ⟨ti, stp, since, hT, -, -, h⟩ | ⟨ti, stp, -, hg, h⟩ <;> rw [h]
  · exact pastOut_same hN []
  · exact pastOut_keeps (KeepsPast.enterReady (KeepsPast.refl _ hN) (hE ti hT.1))
  · exact pastOut_keeps (KeepsPast.waitAgent
      (KeepsPast.forgetRunningAgent (KeepsPast.mootOwed (KeepsPast.refl _ hN))) (hE ti hT.1))
  · exact pastOut_keeps (KeepsPast.handGroup (KeepsPast.refl _ hN) (isStepPlace_of_grouped hg))

/-- The owner's sign-off (INFRA-6532 S4): a refusal writes no task, and otherwise the acceptance's row is written and
the settle of the attestations runs, each of whose rounds runs the sign-off pass. -/
theorem pastOut_signOff (s : State) (t : Core.Time) (task : String) (hN : (s.tasks.map (·.id)).Nodup) :
    PastOut s (signOff s t task) := by
  have hk : KeepsPast (ref s) { s, effects := [], «at» := t } := KeepsPast.refl _ hN
  unfold signOff
  dsimp only
  split
  · exact pastOut_refuse hk
  · exact pastOut_keeps (KeepsPast.settleAttestations (KeepsPast.mk hk rfl rfl))

/-- A move back of the task at `ti`, which stands in the list and is not done: written at an earlier place, its wait
cleared and its count raised, in its state, then entered there. -/
theorem KeepsPast.moveBack {a x : Stepping} {ti : Nat} {target : Int64} {reason : String} {n : Notice}
    {w : StepRecord} (h : KeepsPast a x) (hti : ti < x.s.tasks.length)
    (hnd : (x.s.tasks.getD ti default).state ≠ TaskDone) : KeepsPast a (moveBack x ti target reason n w) := by
  have hT : TaskPast a.s ti { x.s.tasks.getD ti default with
      wait := "", «at» := target, pass := (x.s.tasks.getD ti default).pass + 1 } :=
    TaskPast.notDone (h.task ti) rfl hnd
  have hP : KeepsPast a { x with s.tasks := putTask x.s.tasks ti { x.s.tasks.getD ti default with
      wait := "", «at» := target, pass := (x.s.tasks.getD ti default).pass + 1 } } :=
    KeepsPast.put h rfl rfl hT
  have hE : EnterPast a { x.s.tasks.getD ti default with
      wait := "", «at» := target, pass := (x.s.tasks.getD ti default).pass + 1 } :=
    EnterPast.notDone (KeepsPast.fresh_at h hti) rfl hnd
  unfold Workflow.moveBack
  exact KeepsPast.emit (KeepsPast.enter hP hE)

/-- A move back makes no task done: its refusal writes none, and its move enters a running task at an earlier place. -/
theorem pastOut_backward (s : State) (t : Core.Time) (b : Backward) (hN : (s.tasks.map (·.id)).Nodup) :
    PastOut s (backward s t b) := by
  have hk : KeepsPast (ref s) { s, effects := [], «at» := t } := KeepsPast.refl _ hN
  unfold backward
  split
  · exact pastOut_refuse hk
  · rename_i ti target hj
    have hM := S6Judge.backwardJudge_applied hj
    have hnd : (s.tasks.getD ti default).state ≠ TaskDone := by rw [hM.running]; decide
    refine pastOut_keeps ?_
    unfold applyBackward
    dsimp only
    refine kp_ite ?_ (KeepsPast.emit ?_) <;> refine KeepsPast.moveBack ?_ ?_ ?_ <;> split
    all_goals first
      | exact KeepsPast.emit (KeepsPast.mk hk rfl rfl)
      | exact KeepsPast.mk hk rfl rfl
      | (rw [emit_eq]; exact hM.index)
      | exact hM.index
      | (rw [emit_eq]; exact hnd)
      | exact hnd

/-- What a retry's or a lost worker's decision does makes no task done: a start held again sets only its task's
wait, a start held for the children writes its task awaiting them, a step entered enters a running task as a move's
entry does, and an owe, a re-send or the notice of a stop writes no task. -/
theorem pastOut_restartOut (s : State) (t : Core.Time) (j : Restart) (hN : (s.tasks.map (·.id)).Nodup)
    (hrh : ∀ ti start since, j = .rehold ti start since → ti < s.tasks.length)
    (hen : ∀ ti fresh reason, j = .enter ti fresh reason → ti < s.tasks.length) :
    PastOut s (restartOut s t j) := by
  have hk : KeepsPast (ref s) { s, effects := [], «at» := t } := KeepsPast.refl _ hN
  cases j with
  | refused status code words => exact pastOut_refuse hk
  | nothing => exact pastOut_same hN []
  | rehold ti start since =>
    exact pastOut_keeps (KeepsPast.waitAgent (KeepsPast.forgetRunningAgent (KeepsPast.mootOwed hk))
      (KeepsPast.fresh_at hk (hrh ti start since rfl)))
  | reowe o lost =>
    rw [S6Judge.restartOut_reowe_eq]
    exact pastOut_keeps (KeepsPast.owe (KeepsPast.keepLost hk))
  | resend o => exact pastOut_keeps (KeepsPast.emit hk)
  | enter ti fresh reason =>
    rw [S6Judge.restartOut_enter_eq]
    exact pastOut_keeps (KeepsPast.enter hk (KeepsPast.fresh_at hk (hen ti fresh reason rfl)))
  | stopped o lost limit =>
    rw [S6Judge.restartOut_stopped_eq]
    exact pastOut_keeps (KeepsPast.emit (KeepsPast.keepLost hk))
  | awaitChildren ti reason =>
    rw [S6Judge.restartOut_awaitChildren_eq]
    exact pastOut_keeps (KeepsPast.awaitChildren hk (hk.task ti))

/-- Every step of the copy, from a state with distinct task ids, writes a stepping the walk reaches. -/
theorem step_pastOut (s : State) (e : Event) (hN : (s.tasks.map (·.id)).Nodup) : PastOut s (step s e) := by
  unfold step
  by_cases h1 : (e.kind == EventReport) = true
  · simp only [h1, ↓reduceIte]
    exact pastOut_report _ _ _ hN
  by_cases h2 : (e.kind == EventDelivered) = true
  · simp only [h1, h2, Bool.false_eq_true, ↓reduceIte]
    exact pastOut_keeps (KeepsPast.closeOwed (KeepsPast.refl _ hN))
  by_cases h3 : (e.kind == EventPullRequest) = true
  · simp only [h1, h2, h3, Bool.false_eq_true, ↓reduceIte]
    exact pastOut_pullRequestEvent _ _ _ hN
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte]
    exact pastOut_agentAvailable _ _ _ _ hN
  by_cases h7 : (e.kind == EventAwaitAgent) = true
  · simp only [h1, h2, h3, h4, h7, Bool.false_eq_true, ↓reduceIte]
    exact pastOut_awaitAgent _ _ _ hN
  by_cases h8 : (e.kind == EventSettle) = true
  · simp only [h1, h2, h3, h4, h7, h8, Bool.false_eq_true, ↓reduceIte]
    unfold settle
    exact pastOut_keeps (KeepsPast.returnLacking (KeepsPast.joinCarried
      (KeepsPast.releaseHeldRetro (KeepsPast.endOverRuns (KeepsPast.settleAttestations
        (KeepsPast.releaseVerifying (KeepsPast.refl _ hN)))))))
  by_cases h9 : (e.kind == EventSettleStart) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]
    unfold settleStart
    exact pastOut_keeps (KeepsPast.endOverRuns (KeepsPast.refl _ hN))
  by_cases h6 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact pastOut_agentAvailable _ _ _ _ hN
  by_cases h10 : (e.kind == EventSignOff) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, Bool.false_eq_true, ↓reduceIte]
    exact pastOut_signOff _ _ _ hN
  by_cases h11 : (e.kind == EventBackward) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, Bool.false_eq_true, ↓reduceIte]
    exact pastOut_backward _ _ _ hN
  by_cases h12 : (e.kind == EventRetry) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, Bool.false_eq_true, ↓reduceIte]
    exact pastOut_restartOut _ _ _ hN (fun _ _ _ hj => (S6Judge.retryJudge_rehold hj).index)
      (fun _ _ _ hj => (S6Judge.retryJudge_enter hj).index)
  by_cases h13 : (e.kind == EventWorkerLost) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, h13, Bool.false_eq_true, ↓reduceIte]
    exact pastOut_restartOut _ _ _ hN
      (fun _ _ _ hj => by exact absurd hj (S6Judge.workerLostJudge_ne_rehold _ _ _ _ _ _))
      (fun _ _ _ hj => by exact absurd hj (S6Judge.workerLostJudge_ne_enter _ _ _ _ _ _))
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, h10, h11, h12, h13, Bool.false_eq_true, ↓reduceIte]
    exact pastOut_same hN []

end DoneKept

open DoneKept

/-- 7a(3): on a plan that does not attest, the copy's `step` makes a task done only past its last step. -/
theorem unattested_done_past_last : UnattestedDonePastLast step :=
  fun s e hN => pastLastAt_of (step_pastOut s e hN)

/-- 7a(1) and 7a(3) at each step of every run of the copy's `step` from a state with distinct task ids. -/
theorem run_done_as_r7 : RunDoneAsR7 step := by
  intro s es hN k _
  have hNx := run_nodup (es.take k) hN
  exact ⟨attestedAt_of hNx, unattested_done_past_last _ _ hNx⟩

/-- info: 'Workflow.unattested_done_past_last' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unattested_done_past_last
/-- info: 'Workflow.run_done_as_r7' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_done_as_r7

end Workflow
