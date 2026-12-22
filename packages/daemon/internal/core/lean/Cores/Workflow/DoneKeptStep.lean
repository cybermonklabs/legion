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
        default true start.failed (hsp p List.mem_cons_self)
      refine KeepsPast.handMembers ps _
        (KeepsPast.enterMember h (isStepPlace_eq_true (hsp p List.mem_cons_self)).2.2) ?_
      rw [hm]
      exact fun q hq => hsp q (List.mem_cons_of_mem _ hq)

private theorem KeepsPast.clearOwedHandOffWait {a x : Stepping} {ti from_ : Nat} (h : KeepsPast a x) :
    KeepsPast a (clearOwedHandOffWait x ti from_) := by
  unfold Workflow.clearOwedHandOffWait
  dsimp only
  split
  · exact KeepsPast.put h rfl rfl (TaskPast.congr (h.task ti) rfl rfl rfl)
  · exact h

/-- A group's hand-off (`handGroup`) of a task that stands at a step place: its members' entries. -/
theorem KeepsPast.handGroup {a x : Stepping} {ti : Nat} {start : Owe} (h : KeepsPast a x)
    (hsp : isStepPlace (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» = true) :
    KeepsPast a (handGroup x ti start) := by
  let t := x.s.tasks.getD ti default
  let pre := handGroupPreflight x t (groupOf t)
  have hp := (HandGroup.handGroupPreflight_retires x t (groupOf t)).state
  have ht : pre.s.tasks = x.s.tasks := by simpa only using congrArg State.tasks hp
  have ha : pre.s.attests = x.s.attests := by simpa only using congrArg State.attests hp
  have key : ∀ (start' : Owe) (cy : List GroupReport),
      KeepsPast a (handMembers ti start' (groupOf t) { pre with carry := cy }) := by
    intro _ _
    apply KeepsPast.handMembers _ _ (KeepsPast.mk h ht ha)
    change ∀ p ∈ groupOf t, isStepPlace (pre.s.tasks.getD ti default) p = true
    rw [ht]
    exact fun p hp => mem_groupOf_isStepPlace hsp hp
  unfold Workflow.handGroup
  dsimp only
  exact KeepsPast.clearOwedHandOffWait (KeepsPast.mk (key _ _) rfl rfl)

theorem KeepsPast.startMemberWait {a x : Stepping} {ti i : Nat} (h : KeepsPast a x)
    (hm : memberStanding (x.s.tasks.getD ti default) (x.s.agentWaiters.getD i default).place = true) :
    KeepsPast a (startMemberWait x ti i) := by
  obtain ⟨-, -, hg, hp⟩ := memberStanding_parts hm
  have hph := (isStepPlace_eq_true (mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hp)).2.2
  unfold Workflow.startMemberWait
  exact KeepsPast.enterReady_step (KeepsPast.mk (KeepsPast.removeAgentWait (KeepsPast.emit h)) rfl rfl) hph

private theorem KeepsPast.ofMemberFrame {a x y : Stepping} (h : KeepsPast a x)
    (hf : y.s.tasks.map withoutMemberWrite = x.s.tasks.map withoutMemberWrite)
    (hat : y.s.attests = x.s.attests) : KeepsPast a y := by
  have hl : y.s.tasks.length = x.s.tasks.length := by simpa only [List.length_map] using congrArg List.length hf
  refine ⟨h.1, hat.trans h.2.1, hl.trans h.2.2.1, fun i => ?_⟩
  have ht : TaskPast a.s i (withoutMemberWrite (x.s.tasks.getD i default)) := h.task i
  rw [← withoutMemberWrite_getD hf i] at ht
  exact ht

private theorem KeepsPast.enterGroupAgain {a x : Stepping} {ti : Nat} {p : Int64} (h : KeepsPast a x)
    (hti : ti < x.s.tasks.length) (hr : (x.s.tasks.getD ti default).state = TaskRunning) :
    KeepsPast a (enterGroupAgain x ti p) := by
  unfold Workflow.enterGroupAgain
  have hn : (x.s.tasks.getD ti default).state ≠ TaskDone := by rw [hr]; decide
  exact KeepsPast.enter (KeepsPast.put (KeepsPast.mootOwed h) rfl rfl (TaskPast.notDone (h.task ti) rfl hn))
    (EnterPast.notDone (h.fresh_at hti) rfl hn)

private theorem KeepsPast.returnGroupAttested {a x : Stepping} {ti : Nat} {reports : List MemberReport}
    (h : KeepsPast a x) : KeepsPast a (returnGroupAttested x ti reports).2 := by
  have hhold : ∀ (rs : List MemberReport) (acc : Stepping × Bool × List GroupFailure), KeepsPast a acc.1 →
      KeepsPast a (holdMembersAttested ti rs acc).1 := by
    intro rs
    induction rs with
    | nil => exact fun _ hz => hz
    | cons m ms ih =>
      rintro ⟨z, held, fs⟩ hz
      simp only [holdMembersAttested]
      split
      · apply ih
        unfold holdAttestedAt
        simp only [Id.run_bind, Id.run_pure, id_run, id_pure, id_bind]
        split
        · exact hz
        · split
          · exact hz
          · exact kp_forIn (KeepsPast.waitAttestation hz) fun _ _ _ hk => KeepsPast.tellInputHead hk
      · exact ih _ hz
  have hret : ∀ (task : String) (c : Handoff) (fs : List GroupFailure) (z : Stepping), KeepsPast a z →
      KeepsPast a (fs.foldl (fun y f => returnFailedInput y task f c) z) := by
    intro task c fs
    induction fs with
    | nil => exact fun _ hz => hz
    | cons f fs ih =>
      intro z hz
      apply ih
      by_cases hv : aTaskVerifies z.s.tasks = true
      · unfold Workflow.returnFailedInput
        simp only [hv, ↓reduceIte]
        split
        · exact hz
        · exact KeepsPast.waitVerifying hz
      · rw [returnFailedInput_eq _ _ _ _ (Bool.eq_false_iff.mpr hv)]
        exact KeepsPast.returnInputStep hz
  have hend : ∀ (T : Task) (rs : List MemberReport) (z : Stepping), KeepsPast a z → KeepsPast a (endMembersHeld T rs z) := by
    intro T rs
    induction rs with
    | nil => exact fun _ hz => hz
    | cons m ms ih => exact fun z hz => ih _ (KeepsPast.emit hz)
  unfold Workflow.returnGroupAttested
  dsimp only
  split
  · exact h
  · split
    · exact h
    · let R := holdMembersAttested ti reports (x, false, [])
      let task := (x.s.tasks.getD ti default).id
      let c := carriedReport (carriedOf reports true)
      have hh : KeepsPast a R.1 := hhold reports (x, false, []) h
      have hq := hret task c R.2.2 { R.1 with carry := groupReportsOf reports } (KeepsPast.mk hh rfl rfl)
      exact hend _ _ _ (KeepsPast.put (KeepsPast.mk hq rfl rfl) rfl rfl (hq.task ti))

private theorem KeepsPast.returnGroup {a x : Stepping} {ti : Nat} {reports : List MemberReport} (h : KeepsPast a x)
    (hti : ti < x.s.tasks.length) (hr : (x.s.tasks.getD ti default).state = TaskRunning) :
    KeepsPast a (returnGroup x ti reports) := by
  unfold Workflow.returnGroup
  dsimp only
  split
  · unfold tellGroupFailuresOnMain
    refine foldl_cases (KeepsPast a) _ ?_ reports x h
    intro y m hy
    unfold tellGroupFailureOnMain
    dsimp only
    repeat' split
    all_goals first | exact hy | exact KeepsPast.emit (KeepsPast.mk hy rfl rfl)
  split
  · exact KeepsPast.returnGroupAttested h
  · let T := x.s.tasks.getD ti default
    let carried := failedOwn reports (carriedOf reports true)
    let target := groupReturnTarget T (returnPlace (memberView T T.«at») 0) reports
    let E := (endGroupRuns x T reports carried target).1
    have hf := endGroupRuns_tasks x T reports carried target
    have he : KeepsPast a E := h.same hf (endGroupRuns_attests _ _ _ _ _)
    apply KeepsPast.mk (KeepsPast.returnWork (KeepsPast.put he rfl rfl (h.task ti)) ?_ ?_) rfl rfl
    · simp only [putTask, List.length_set, hf]
      exact hti
    · intro hd
      simp only [putTask, List.getD_eq_getElem?_getD, List.getElem?_set_self (by rw [hf]; exact hti), Option.getD_some,
        hr] at hd
      exact absurd hd (by decide)

private theorem KeepsPast.passGroup {a x : Stepping} {ti : Nat} {reports : List MemberReport} (h : KeepsPast a x)
    (hr : (x.s.tasks.getD ti default).state = TaskRunning) : KeepsPast a (passGroup x ti reports) := by
  unfold Workflow.passGroup
  dsimp only
  let T := x.s.tasks.getD ti default
  let E := (endGroupRuns x T reports (carriedOf reports false) 0).1
  have he : KeepsPast a E := h.same (endGroupRuns_tasks _ _ _ _ _) (endGroupRuns_attests _ _ _ _ _)
  have hn : T.state ≠ TaskDone := by rw [show T.state = TaskRunning from hr]; decide
  exact KeepsPast.mk (KeepsPast.moveOn (KeepsPast.put he rfl rfl (TaskPast.notDone (h.task ti) rfl hn))) rfl rfl

theorem KeepsPast.settleGroup {a x : Stepping} {ti : Nat} {inputWaiters : List AgentWaiter} (h : KeepsPast a x) :
    KeepsPast a (settleGroup x ti inputWaiters) := by
  unfold Workflow.settleGroup
  simp only [Id.run_bind, Id.run_pure, id_run, id_bind, id_pure]
  split
  · exact h
  · rename_i hguard
    have hr : (x.s.tasks.getD ti default).state = TaskRunning :=
      Classical.byContradiction fun hn => hguard (by simp [hn])
    have hg : grouped (x.s.tasks.getD ti default) = true :=
      Classical.byContradiction fun hn => hguard (by simp [Bool.eq_false_iff.mpr hn])
    have hti : ti < x.s.tasks.length := by
      by_cases hi : ti < x.s.tasks.length
      · exact hi
      · rw [Workflow.getD_default_of_le (Nat.le_of_not_gt hi)] at hg
        exact absurd hg (by decide)
    have hs := startWaitingMembers_same x ti hg inputWaiters
    split
    · exact h.same hs.1 hs.2
    · split
      · exact h
      · split
        · exact h.ofMemberFrame (rerunMembers_same x ti _ _ hg).1 (rerunMembers_same x ti _ _ hg).2
        · split
          · exact KeepsPast.enterGroupAgain h hti hr
          · split
            · exact KeepsPast.returnGroup h hti hr
            · split
              · exact h
              · exact KeepsPast.passGroup h hr

theorem KeepsPast.releaseImplementation {a x : Stepping} {ti : Nat} {tells : Bool} (h : KeepsPast a x)
    (hti : ti < x.s.tasks.length) : KeepsPast a (releaseImplementation x ti tells) := by
  ok_unfold [Workflow.releaseImplementation]
  repeat' kp_step
  all_goals first | exact hti | assumption

private theorem KeepsPast.releaseGroupImplementation {a x : Stepping} {ti : Nat} {tells : Bool}
    {inputWaiters : List AgentWaiter} (h : KeepsPast a x) (hti : ti < x.s.tasks.length)
    (hg : grouped (x.s.tasks.getD ti default) = true) (hr : (x.s.tasks.getD ti default).state = TaskRunning) :
    KeepsPast a (releaseGroupImplementation x ti tells inputWaiters) := by
  refine releaseGroupImplementation_inv (KeepsPast a) h hti hg (fun _ h => KeepsPast.settleGroup h) ?_
  intro b p hb he hp _
  let V := releaseMemberView b ti p
  let R := Workflow.releaseImplementation V ti tells
  let first := (x.s.tasks.getD ti default).«at»
  have hi : ti < b.s.tasks.length := by rw [he]; exact hti
  have hB : (b.s.tasks.getD ti default).state = TaskRunning := by rw [he]; exact hr
  have hv : KeepsPast a V := KeepsPast.put hb rfl rfl (TaskPast.notDone (hb.task ti) rfl (by
    change (b.s.tasks.getD ti default).state ≠ TaskDone
    rw [hB]
    decide))
  have hR : KeepsPast a R := KeepsPast.releaseImplementation hv
    (by simpa only [V, releaseMemberView, putTask, List.length_set] using hi)
  obtain ⟨hf, hQuiet, _⟩ := releaseMember_frame b tells hi hp
  obtain ⟨hsh, hs, _⟩ := memberTaskAfter_doneFields (R.s.tasks.getD ti default) (R.group.getD { place := 0 }) first
  have hA : KeepsPast a (afterTake R ti first) :=
    KeepsPast.put hR rfl rfl (TaskPast.notDone (hR.task ti) hsh (by rw [hs, hf.1, hB]; decide))
  rw [afterMemberReport_eq, hQuiet]
  simp only [Bool.false_eq_true, ↓reduceIte]
  apply kp_ite
  · exact KeepsPast.settleGroup (hA.same (forgetMember_tasks _ _ _) (by unfold forgetMember; split <;> rfl))
  · exact hA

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
  | moveOn c n w hp _ => exact KeepsPast.moveOn (pre_past hN hp).1
  | returnWork c reason n w hp _ =>
    obtain ⟨hk, hs⟩ := pre_past hN hp
    exact KeepsPast.returnWork hk (by rw [hk.2.2.1]; exact hlt) fun hd => Or.inl ((hs _) ▸ hd)
  | settleRound row before at' c n w hp _ =>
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

theorem pastOut_refuse {s : State} {X : Stepping} {status : Int64} {code w : String} (h : KeepsPast (ref s) X) :
    PastOut s (refuse X status code w) :=
  pastOut_keeps (KeepsPast.emit
    (f := { (default : Effect) with kind := EffectRefuse, refuse := { status, code, words := w } }) h)

theorem pastOut_refuseSpent {s : State} {X : Stepping} {r : Report} {code w : String} (h : KeepsPast (ref s) X) :
    PastOut s (refuseSpent X r code w) :=
  pastOut_refuse (KeepsPast.spend h)

private theorem pastOut_reportOn (s : State) (t : Core.Time) (r : Report) (hN : (s.tasks.map (·.id)).Nodup) :
    PastOut s (reportOn { s, effects := [], «at» := t } r).out := by
  have hk : KeepsPast (ref s) { s, effects := [], «at» := t } := KeepsPast.refl _ hN
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [reportOn_invalidReturnTo h]
    exact pastOut_refuse hk
  · rw [reportOn_noRun h]
    obtain ⟨code, w, h1⟩ :=
      servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [h1]
    exact pastOut_refuse hk
  · obtain ⟨w, hw⟩ := reportOn_stale (t := t) (g := none) h
    rw [hw]
    exact pastOut_refuseSpent hk
  · obtain ⟨code, w, hw⟩ := reportOn_noTask (t := t) (g := none) h
    rw [hw]
    exact pastOut_refuseSpent hk
  · obtain ⟨w, hw⟩ := reportOn_author (t := t) (g := none) h
    rw [hw]
    exact pastOut_refuse hk
  · obtain ⟨w, hw⟩ := reportOn_superseded (t := t) (g := none) h
    rw [hw]
    exact pastOut_refuse hk
  · obtain ⟨code, w, hw⟩ := reportOn_ahead (t := t) (g := none) h
    rw [hw]
    exact pastOut_refuse hk
  · obtain ⟨w, hw⟩ := reportOn_behind (t := t) (g := none) h
    rw [hw]
    exact pastOut_refuse (kp_ite (kp_ite (KeepsPast.emit hk) (KeepsPast.owe hk)) hk)
  · obtain ⟨w, hw⟩ := reportOn_stalePlace (t := t) (g := none) h
    rw [hw]
    exact pastOut_refuse hk
  · rcases reportOn_later (t := t) (g := none) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]
      exact pastOut_refuseSpent hk
    · rw [hw]
      exact pastOut_refuse hk
  · obtain ⟨st, hR, hout⟩ := C5Reach.reportOn_takenAt (t := t) h
    rw [hout]
    exact pastOut_of (KeepsPast.settleAttestations
      (reachAt_past hN (C5Frames.taskIndex_found (OfTask.bools h.1.1.1).2.1).1 hR))

theorem pastOut_report (s : State) (t : Core.Time) (r : Report) (hN : (s.tasks.map (·.id)).Nodup) :
    PastOut s (report s t r) := by
  have hMember (ti : Nat) (m : Int64) :
      PastOut s (afterMemberReport (reportOn (memberStart s t ti m) r) ti
        (s.tasks.getD ti default).«at» s.agentWaiters).out := by
    let X := reportOn (memberStart s t ti m) r
    let A := afterTake X ti (s.tasks.getD ti default).«at»
    obtain ⟨hf, hat⟩ := memberReport_afterTake s t r ti m
    have ha : KeepsPast (ref s) A := (KeepsPast.refl _ hN).ofMemberFrame hf hat
    have hs : ∀ id p, KeepsPast (ref s) (settleGroup (forgetMember A id p) ti s.agentWaiters) := fun id p =>
      KeepsPast.settleGroup (ha.same (forgetMember_tasks A id p) (by unfold forgetMember; split <;> rfl))
    change PastOut s (afterMemberReport X ti (s.tasks.getD ti default).«at» s.agentWaiters).out
    rw [afterMemberReport_eq]
    split
    · exact pastOut_of (KeepsPast.settleAttestations (kp_ite (hs _ _) ha))
    · exact pastOut_of (kp_ite (hs _ _) ha)
  refine report_by_member (PastOut s) (fun _ => pastOut_reportOn s t r hN) ?_ (fun ti m _ _ _ => hMember ti m)
  intro ti m hm h0 _
  unfold lateMember
  dsimp only
  rw [reportMember_place hm h0]
  split
  · exact pastOut_reportOn s t r hN
  · split
    · exact hMember ti m
    · exact pastOut_refuse (KeepsPast.refl _ hN)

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
       first
         | (obtain ⟨hi, hg, hr⟩ := groupEvent_parts (show groupEvent s p = true from ‹_›)
            exact KeepsPast.releaseGroupImplementation ha hi hg hr)
         | skip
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
         all_goals assumption)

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
  · exact pastOut_keeps (KeepsPast.clearOwedHandOffWait
      (KeepsPast.mk (KeepsPast.enterReady (KeepsPast.refl _ hN) (hE ti hT.1)) rfl rfl))
  · exact pastOut_keeps (KeepsPast.waitAgent
      (KeepsPast.forgetRunningAgent (KeepsPast.mootOwed (KeepsPast.refl _ hN))) (hE ti hT.1))
  · exact pastOut_keeps (KeepsPast.handGroup (KeepsPast.refl _ hN) (isStepPlace_of_grouped hg))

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
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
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
