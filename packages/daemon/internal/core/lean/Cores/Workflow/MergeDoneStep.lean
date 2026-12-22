import Cores.Workflow.MergeDoneWalk
import Cores.Workflow.MergedNeverBackStep
import Cores.Workflow.DoneKeptStep

/-!
# 7a(2) over every step and every run: a task that merges is made verifying or done only once its work is on main

`merging_done_on_main`: every event of the copy's `step`, from every state whose tasks meet the rows' contract and the
loader's contract on tasks that merge (`DoneKept.MergeContract`), makes a task that merges verifying or done only where
its own work is on main (`DoneKept.MergingDoneOnMain`). Each event's output is a stepping the walk (`MergeDoneWalk.lean`)
reaches from the input (`MainOut`). A taken report reaches its move through `RReach`, which keeps the branch it takes and
that the report's task stands at a step of its line that is no merge. The settle of the attestations moves only a task
that waits for its attestation, which no task does at a merge. `run_merging_done_on_main` is 7a(2) at each step of
every run: a step keeps both contracts (`step_keeps_mergeContract`).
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
attestation at a step of its line. -/
theorem settleBody_moves (settled : State) (t : Task) (st : Stepping) :
    ∃ y, MergedNeverBack.settleBody settled t st = ForInStep.yield y ∧
      (y = st ∨ (∃ c, y = rejoinAttester st (taskIndex st.s.tasks t.id).1 c) ∨
        t.wait = WaitAttestation ∧ (stepAt t t.«at»).2 = true ∧
          ∃ c e w, y = moveOn st (taskIndex st.s.tasks t.id).1 c e w) := by
  unfold MergedNeverBack.settleBody
  simp only [Id.run_pure, Id.run_bind, bind, pure]
  repeat' split
  all_goals first
    | exact ⟨_, rfl, Or.inl rfl⟩
    | exact ⟨_, rfl, Or.inr (Or.inl ⟨_, rfl⟩)⟩
    | (refine ⟨_, rfl, Or.inr (Or.inr ⟨?_, ?_, _, _, _, rfl⟩)⟩ <;> simp_all)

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
    rcases hc with rfl | ⟨b, rfl⟩ | ⟨hwt, hok, c, e, w, rfl⟩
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
      refine ⟨KeepsMain.moveOn hy (by rw [hstep]; exact hok) (by rw [hstep]; exact hph), ?_⟩
      exact hother _ (SettleFrame.moveOn_frame y _ c e w hti hy.nodup).1
  exact hP.1

/-- A group's hand-off to its members (`handMembers`), each at a step place of the task at `ti`: each member's entry
keeps the walk (`KeepsMain.enterMember`, no member is a merge) and writes no task (`Rows.enterMember_tasks`). -/
theorem KeepsMain.handMembers {a : Stepping} {ti : Nat} {start : Owe} :
    ∀ (ps : List Int64) (x : Stepping), KeepsMain a x →
      (∀ p ∈ ps, isStepPlace (x.s.tasks.getD ti default) p = true) → KeepsMain a (handMembers ti start ps x)
  | [], _, h, _ => h
  | p :: ps, x, h, hsp => by
    simp only [Workflow.handMembers]
    split
    · exact KeepsMain.handMembers ps x h fun q hq => hsp q (List.mem_cons_of_mem _ hq)
    · have hm := Rows.enterMember_tasks x (x.s.tasks.getD ti default) p start.movedBack start.report start.reason
        default true start.failed (hsp p List.mem_cons_self)
      refine KeepsMain.handMembers ps _
        (KeepsMain.enterMember h (isStepPlace_eq_true (hsp p List.mem_cons_self)).2.2) ?_
      rw [hm]
      exact fun q hq => hsp q (List.mem_cons_of_mem _ hq)

private theorem KeepsMain.clearOwedHandOffWait {a x : Stepping} {ti from_ : Nat} (h : KeepsMain a x) :
    KeepsMain a (clearOwedHandOffWait x ti from_) := by
  unfold Workflow.clearOwedHandOffWait
  dsimp only
  split
  · exact KeepsMain.put h rfl (TaskMain.waitOff (h.task ti) rfl rfl rfl rfl (by decide))
  · exact h

/-- A group's hand-off (`handGroup`) of a task that stands at a step place: its members' entries. -/
theorem KeepsMain.handGroup {a x : Stepping} {ti : Nat} {start : Owe} (h : KeepsMain a x)
    (hsp : isStepPlace (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» = true) :
    KeepsMain a (handGroup x ti start) := by
  let t := x.s.tasks.getD ti default
  let pre := handGroupPreflight x t (groupOf t)
  have ht : pre.s.tasks = x.s.tasks := by
    simpa only using congrArg State.tasks (HandGroup.handGroupPreflight_retires x t (groupOf t)).state
  have key : ∀ (start' : Owe) (cy : List GroupReport),
      KeepsMain a (handMembers ti start' (groupOf t) { pre with carry := cy }) := by
    intro _ _
    apply KeepsMain.handMembers _ _ (KeepsMain.mk h ht)
    change ∀ p ∈ groupOf t, isStepPlace (pre.s.tasks.getD ti default) p = true
    rw [ht]
    exact fun p hp => mem_groupOf_isStepPlace hsp hp
  unfold Workflow.handGroup
  dsimp only
  exact KeepsMain.clearOwedHandOffWait (KeepsMain.mk (key _ _) rfl)

theorem KeepsMain.startMemberWait {a x : Stepping} {ti i : Nat} (h : KeepsMain a x)
    (hm : memberStanding (x.s.tasks.getD ti default) (x.s.agentWaiters.getD i default).place = true) :
    KeepsMain a (startMemberWait x ti i) := by
  obtain ⟨-, -, hg, hp⟩ := memberStanding_parts hm
  have hph := (isStepPlace_eq_true (mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hp)).2.2
  unfold Workflow.startMemberWait
  exact KeepsMain.enterReady_step (KeepsMain.mk (KeepsMain.removeAgentWait (KeepsMain.emit h)) rfl) hph

private theorem KeepsMain.ofMemberFrame {a x y : Stepping} (h : KeepsMain a x)
    (hf : y.s.tasks.map withoutMemberWrite = x.s.tasks.map withoutMemberWrite) : KeepsMain a y := by
  have hl : y.s.tasks.length = x.s.tasks.length := by simpa only [List.length_map] using congrArg List.length hf
  refine ⟨h.1, h.2.1, hl.trans h.2.2.1, fun i => ?_⟩
  have ht : TaskMain a.s i (withoutMemberWrite (x.s.tasks.getD i default)) := h.task i
  rw [← withoutMemberWrite_getD hf i] at ht
  exact ht

private theorem KeepsMain.enterGroupAgain {a x : Stepping} {ti : Nat} {p : Int64} (h : KeepsMain a x)
    (hti : ti < x.s.tasks.length) (hw : (x.s.tasks.getD ti default).wait ≠ WaitAttestation) :
    KeepsMain a (enterGroupAgain x ti p) := by
  unfold Workflow.enterGroupAgain
  have ht := TaskMain.waitOff (T' := { x.s.tasks.getD ti default with «at» := p })
    (h.task ti) rfl rfl rfl rfl hw
  exact KeepsMain.enter (KeepsMain.put (KeepsMain.mootOwed h) rfl ht) (h.enter_at hti rfl ht)

private theorem KeepsMain.returnGroupAttested {a x : Stepping} {ti : Nat} {reports : List MemberReport}
    (h : KeepsMain a x) (hti : ti < x.s.tasks.length)
    (hph : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.phase ≠ Merging) :
    KeepsMain a (returnGroupAttested x ti reports).2 := by
  let K := fun z : Stepping => KeepsMain a z ∧
    (stepAt (z.s.tasks.getD ti default) (z.s.tasks.getD ti default).«at»).1.phase ≠ Merging
  have hhold : ∀ (rs : List MemberReport) (acc : Stepping × Bool × List GroupFailure), K acc.1 →
      K (holdMembersAttested ti rs acc).1 := by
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
          · refine forIn_inv K ⟨KeepsMain.waitAttestation hz.1 hz.2, ?_⟩ fun _ _ p hp => ?_
            · have hi : ti < z.s.tasks.length := by rw [hz.1.2.2.1, ← h.2.2.1]; exact hti
              rw [(waitAttestation_getD z ti).2, Rows.stepAt_congr (waitAttestation_line z ti hi)]
              exact hz.2
            · exact ⟨KeepsMain.tellInputHead hp.1, by rw [tellInputHead_tasks]; exact hp.2⟩
      · exact ih _ hz
  have hret : ∀ (task : String) (c : Handoff) (fs : List GroupFailure) (z : Stepping), KeepsMain a z →
      KeepsMain a (fs.foldl (fun y f => returnFailedInput y task f c) z) := by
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
        · exact KeepsMain.waitVerifying hz
      · rw [returnFailedInput_eq _ _ _ _ (Bool.eq_false_iff.mpr hv)]
        exact KeepsMain.returnInputStep hz
  have hend : ∀ (T : Task) (rs : List MemberReport) (z : Stepping), KeepsMain a z → KeepsMain a (endMembersHeld T rs z) := by
    intro T rs
    induction rs with
    | nil => exact fun _ hz => hz
    | cons m ms ih => exact fun z hz => ih _ (KeepsMain.emit hz)
  unfold Workflow.returnGroupAttested
  dsimp only
  split
  · exact h
  · split
    · exact h
    · let R := holdMembersAttested ti reports (x, false, [])
      let task := (x.s.tasks.getD ti default).id
      let c := carriedReport (carriedOf reports true)
      have hh : KeepsMain a R.1 := (hhold reports (x, false, []) ⟨h, hph⟩).1
      have hq := hret task c R.2.2 { R.1 with carry := groupReportsOf reports } (KeepsMain.mk hh rfl)
      exact hend _ _ _ (KeepsMain.put (KeepsMain.mk hq rfl) rfl (hq.task ti))

private theorem KeepsMain.returnGroup {a x : Stepping} {ti : Nat} {reports : List MemberReport} (h : KeepsMain a x)
    (hti : ti < x.s.tasks.length) (hph : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.phase ≠ Merging) :
    KeepsMain a (returnGroup x ti reports) := by
  unfold Workflow.returnGroup
  dsimp only
  split
  · unfold tellGroupFailuresOnMain
    refine foldl_cases (KeepsMain a) _ ?_ reports x h
    intro y m hy
    unfold tellGroupFailureOnMain
    dsimp only
    repeat' split
    all_goals first | exact hy | exact KeepsMain.emit (KeepsMain.mk hy rfl)
  split
  · exact KeepsMain.returnGroupAttested h hti hph
  · let T := x.s.tasks.getD ti default
    let carried := failedOwn reports (carriedOf reports true)
    let target := groupReturnTarget T (returnPlace (memberView T T.«at») 0) reports
    let E := (endGroupRuns x T reports carried target).1
    have hf := endGroupRuns_tasks x T reports carried target
    have he : KeepsMain a E := h.same hf
    apply KeepsMain.mk (KeepsMain.returnWork (KeepsMain.put he rfl (h.task ti)) ?_) rfl
    simp only [putTask, List.length_set, hf]
    exact hti

private theorem KeepsMain.passGroup {a x : Stepping} {ti : Nat} (h : KeepsMain a x)
    (hti : ti < x.s.tasks.length) (hw : (x.s.tasks.getD ti default).wait ≠ WaitAttestation)
    (hg : grouped (x.s.tasks.getD ti default) = true) :
    let T := x.s.tasks.getD ti default
    KeepsMain a (passGroup x ti ((groupOf T).map (readMember x T))) := by
  let T := x.s.tasks.getD ti default
  let reports := (groupOf T).map (readMember x T)
  have hmem : (groupOf T).getLastD T.«at» ∈ groupOf T := by
    have hlast : ∀ (ps : List Int64) (p : Int64), ps.getLastD p ∈ p :: ps := by
      intro ps
      induction ps with
      | nil => intro p; exact List.mem_cons_self
      | cons q qs ih =>
        intro p
        rw [List.getLastD_cons]
        exact List.mem_cons_of_mem _ (ih q)
    obtain ⟨ps, hp⟩ := groupOf_head T
    rw [hp, List.getLastD_cons]
    exact hlast _ _
  have hsp := isStepPlace_eq_true (mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hmem)
  have hp : (reports.getLastD default).place = (groupOf T).getLastD T.«at» := passGroup_last x T
  let E := (endGroupRuns x T reports (carriedOf reports false) 0).1
  let U := { T with groupTaken := [], groupReturnTo := 0, «at» := (reports.getLastD default).place }
  have he : KeepsMain a E := h.same (endGroupRuns_tasks _ _ _ _ _)
  have hu : TaskMain a.s ti U := TaskMain.waitOff (h.task ti) rfl rfl rfl rfl hw
  let Y := { E with s.tasks := putTask E.s.tasks ti U, carry := groupReportsOf reports }
  have hy : KeepsMain a Y := KeepsMain.put he rfl hu
  have ht : Y.s.tasks.getD ti default = U := by
    have hi : ti < E.s.tasks.length := by rw [he.2.2.1, ← h.2.2.1]; exact hti
    simp only [Y, putTask, List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]
  have hstep : stepAt (Y.s.tasks.getD ti default) (Y.s.tasks.getD ti default).«at» =
      stepAt T ((groupOf T).getLastD T.«at») := by
    rw [ht]
    exact (Rows.stepAt_congr rfl _).trans (congrArg (stepAt T) hp)
  unfold Workflow.passGroup
  exact KeepsMain.mk (KeepsMain.moveOn hy (by rw [hstep]; exact hsp.1) (by rw [hstep]; exact hsp.2.2)) rfl

theorem KeepsMain.settleGroup {a x : Stepping} {ti : Nat} {inputWaiters : List AgentWaiter} (h : KeepsMain a x) :
    KeepsMain a (settleGroup x ti inputWaiters) := by
  unfold Workflow.settleGroup
  simp only [Id.run_bind, Id.run_pure, id_run, id_bind, id_pure]
  split
  · exact h
  · rename_i hguard
    have hw : (x.s.tasks.getD ti default).wait = "" :=
      Classical.byContradiction fun hn => hguard (by simp [hn])
    have hg : grouped (x.s.tasks.getD ti default) = true :=
      Classical.byContradiction fun hn => hguard (by simp [Bool.eq_false_iff.mpr hn])
    have hti : ti < x.s.tasks.length := by
      by_cases hi : ti < x.s.tasks.length
      · exact hi
      · rw [Workflow.getD_default_of_le (Nat.le_of_not_gt hi)] at hg
        exact absurd hg (by decide)
    have hwait : (x.s.tasks.getD ti default).wait ≠ WaitAttestation := by rw [hw]; decide
    have hs := startWaitingMembers_same x ti hg inputWaiters
    split
    · exact h.same hs.1
    · split
      · exact h
      · split
        · exact h.ofMemberFrame (rerunMembers_same x ti _ _ hg).1
        · split
          · exact KeepsMain.enterGroupAgain h hti hwait
          · split
            · exact KeepsMain.returnGroup h hti (isStepPlace_eq_true (isStepPlace_of_grouped hg)).2.2
            · split
              · exact h
              · exact KeepsMain.passGroup h hti hwait hg

theorem KeepsMain.releaseImplementation {a x : Stepping} {ti : Nat} {tells : Bool} (h : KeepsMain a x)
    (hti : ti < x.s.tasks.length) (hok : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).2 = true)
    (hph : (stepAt (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at»).1.phase ≠ Merging) :
    KeepsMain a (releaseImplementation x ti tells) := by
  ok_unfold [Workflow.releaseImplementation]
  repeat' kmn_step
  all_goals first | exact hti | exact hok | exact hph | assumption

private theorem KeepsMain.releaseGroupImplementation {a x : Stepping} {ti : Nat} {tells : Bool}
    {inputWaiters : List AgentWaiter} (h : KeepsMain a x) (hti : ti < x.s.tasks.length)
    (hg : grouped (x.s.tasks.getD ti default) = true) :
    KeepsMain a (releaseGroupImplementation x ti tells inputWaiters) := by
  refine releaseGroupImplementation_inv (KeepsMain a) h hti hg (fun _ h => KeepsMain.settleGroup h) ?_
  intro b p hb he hp _
  let V := releaseMemberView b ti p
  let R := Workflow.releaseImplementation V ti tells
  let first := (x.s.tasks.getD ti default).«at»
  have hi : ti < b.s.tasks.length := by rw [he]; exact hti
  obtain ⟨hQuiet, U, hTasks, hU⟩ := releaseGroupMember_restores b ti p tells hi hp
  have hRecord : TaskMain a.s ti U := by
    refine TaskMain.record (hb.task ti) ?_ ?_ hU.mainFact hU.pullMergedIntoIssueBase hU.state hU.wait hU.at_
    · simp only [DoneOnly.shape, hU.id, hU.needs, hU.line]
    · simp only [onMainByOwnPullRequest, hU.pullState, hU.pullMergedIntoIssueBase]
  have hA : KeepsMain a (afterTake R ti first) := by
    have hLead : (b.s.tasks.getD ti default).«at» = first := by rw [he]
    have hA0 : KeepsMain a (afterTake R ti (b.s.tasks.getD ti default).«at») := KeepsMain.put hb hTasks hRecord
    rwa [hLead] at hA0
  rw [afterMemberReport_eq, hQuiet]
  simp only [Bool.false_eq_true, ↓reduceIte]
  apply kmn_ite
  · exact KeepsMain.settleGroup (hA.same (forgetMember_tasks _ _ _))
  · exact hA

/-- The settle of the attestations: its pass, again until a pass is quiet. -/
theorem KeepsMain.settleAttestations {a x : Stepping} (h : KeepsMain a x) : KeepsMain a (settleAttestations x) :=
  SettleRepeat.settle_inv (KeepsMain a) (fun _ hx => KeepsMain.settlePass hx) x h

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

/-- `C5Reach.ReachAt`, with what each move needs: the report's task stands at a step of its line that is no merge. -/
inductive RReach (s : State) (t : Core.Time) (r : Report) : Stepping → Prop
  | pre {st : Stepping} : C5Reach.Pre s t r st → RReach s t r st
  | moveOn {st : Stepping} (c : Handoff) (n : Notice) (w : StepRecord) : StepMoves s r → C5Reach.Pre s t r st →
      RReach s t r (moveOn st (Case.index s r) c n w)
  | returnWork {st : Stepping} (c : Handoff) (reason : String) (n : Notice) (w : StepRecord) :
      C5Reach.Pre s t r st → RReach s t r (returnWork st (Case.index s r) r.returnTo c reason n w)
  | settleRound {st : Stepping} (row : Row) (before : Round) (at' : Core.Time) (c : Handoff) (n : Notice)
      (w : StepRecord) : StepMoves s r → C5Reach.Pre s t r st →
      RReach s t r (settleRound st (Case.index s r) row before at' c n w)
  | plain {st : Stepping} (f : Effect) : Quiet f → RReach s t r st → RReach s t r (emit st f).2
  | ite {a b : Stepping} {p : Prop} [Decidable p] : RReach s t r a → RReach s t r b →
      RReach s t r (if p then a else b)

/-- The output of a taken report: an `RReach` stepping, after the attestations settle. -/
def RFinishes (s : State) (t : Core.Time) (r : Report) (out : State × List Effect) : Prop :=
  ∃ st, RReach s t r st ∧ out = ((settleAttestations st).s, (settleAttestations st).effects)

theorem rfinishes_ite {s : State} {t : Core.Time} {r : Report} {p : Prop} [Decidable p]
    {a b : Id Stepping} (ha : p → RFinishes s t r a.run.out) (hb : ¬ p → RFinishes s t r b.run.out) :
    RFinishes s t r (if p then a else b).run.out := by
  split
  · exact ha ‹_›
  · exact hb ‹_›

theorem rfinishes_settle {s : State} {t : Core.Time} {r : Report} {st : Stepping} (h : RReach s t r st) :
    RFinishes s t r (reportOn.settleStep st).out := ⟨st, h, rfl⟩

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
    | some ``Workflow.returnWork, false => `(tactic| apply RReach.returnWork)
    | some ``Workflow.settleRound, false => `(tactic| apply RReach.settleRound)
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

set_option maxHeartbeats 1000000 in
/-- A taken report of the task's current run: an `RReach` stepping, settled. -/
theorem report_rfinishes_current {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : Current s r) :
    RFinishes s t r (reportOn { s, effects := [], «at» := t } r).out := by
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
    Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and,
    Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false, Bool.and_self, bne_self_eq_false,
    Option.isSome_none, Option.any_none, f0, g1, g2, g3, fc, l1, l3, l4, l5, l6, l7, l8, fwk]
  repeat' (first | (intro _) | with_reducible apply rfinishes_ite)
  all_goals first | with_reducible apply rfinishes_settle
  all_goals repeat' rreach_step
  all_goals first
    | (apply C5Reach.Pre.base'; rfl)
    | exact stepMoves_of_one ‹_› (by decide)
    | exact stepMoves_of_two ‹_› (by decide) (by decide)

set_option maxHeartbeats 1000000 in
/-- A taken report that is not of the task's current run: rule 17's writes alone, settled. -/
theorem report_rfinishes_left {s : State} {t : Core.Time} {r : Report} (h : Taken s r) (hC : ¬ Current s r) :
    RFinishes s t r (reportOn { s, effects := [], «at» := t } r).out := by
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
    Bool.false_eq_true, ↓reduceIte, Bool.not_true, Bool.not_false, Bool.true_and, Bool.and_true, Bool.false_and,
    Bool.and_false, Bool.true_or, Bool.or_true, Bool.false_or, Bool.or_false, Bool.and_self, bne_self_eq_false,
    Option.isSome_none, Option.any_none, f0, g1, g2, g3, fc, l1, l3, l4, l5, l6, l7, l8, fwk, hlf]
  repeat' (first | (intro _) | with_reducible apply rfinishes_ite)
  all_goals first | with_reducible apply rfinishes_settle
  all_goals repeat' rreach_step
  all_goals (apply C5Reach.Pre.base'; rfl)

theorem report_rfinishes {s : State} {t : Core.Time} {r : Report} (h : Taken s r) :
    RFinishes s t r (reportOn { s, effects := [], «at» := t } r).out := by
  by_cases hC : Current s r
  · exact report_rfinishes_current h hC
  · exact report_rfinishes_left h hC

/-- Rule 17's writes keep every task's shape, own pull request, state, wait and place: the walk holds of them. -/
theorem pre_main {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hc : Rows.Contract s)
    (hm : MergeContract s) (h : C5Reach.Pre s t r st) : KeepsMain { s, effects := [], «at» := t } st := by
  induction h with
  | base row g h =>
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
  | settleRound row before at' c n w hmv hp =>
    obtain ⟨hok, hph⟩ := move_facts hmv hp
    exact KeepsMain.settleRound (pre_main hc hm hp) hok hph
  | plain f _ _ ih =>
    rw [emit_eq]
    exact KeepsMain.mk ih rfl
  | ite _ _ iha ihb =>
    split
    · exact iha
    · exact ihb

/-! ## The events -/

theorem mainOut_refuse {s : State} {t : Core.Time} {X : Stepping} {status : Int64} {code w : String}
    (h : KeepsMain { s, effects := [], «at» := t } X) : MainOut s (refuse X status code w) := by
  unfold refuse
  exact mainOut_of (KeepsMain.emit h)

theorem mainOut_refuseSpent {s : State} {t : Core.Time} {X : Stepping} {r : Report} {code w : String}
    (h : KeepsMain { s, effects := [], «at» := t } X) : MainOut s (refuseSpent X r code w) :=
  mainOut_refuse (KeepsMain.spend h)

private theorem mainOut_reportOn (s : State) (t : Core.Time) (r : Report) (hc : Rows.Contract s)
    (hm : MergeContract s) : MainOut s (reportOn { s, effects := [], «at» := t } r).out := by
  have hk : KeepsMain { s, effects := [], «at» := t } { s, effects := [], «at» := t } :=
    KeepsMain.refl_of (X := { s, effects := [], «at» := t }) hc hm
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [reportOn_invalidReturnTo h]; exact mainOut_refuse hk
  · rw [reportOn_noRun h]
    obtain ⟨code, w, h1⟩ :=
      servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [h1]; exact mainOut_refuse hk
  · obtain ⟨w, hw⟩ := reportOn_stale (t := t) (g := none) h; rw [hw]; exact mainOut_refuseSpent hk
  · obtain ⟨code, w, hw⟩ := reportOn_noTask (t := t) (g := none) h; rw [hw]; exact mainOut_refuseSpent hk
  · obtain ⟨w, hw⟩ := reportOn_author (t := t) (g := none) h; rw [hw]; exact mainOut_refuse hk
  · obtain ⟨w, hw⟩ := reportOn_superseded (t := t) (g := none) h; rw [hw]; exact mainOut_refuse hk
  · obtain ⟨code, w, hw⟩ := reportOn_ahead (t := t) (g := none) h; rw [hw]; exact mainOut_refuse hk
  · obtain ⟨w, hw⟩ := reportOn_behind (t := t) (g := none) h; rw [hw]
    exact mainOut_refuse (kmn_ite (kmn_ite (KeepsMain.emit hk) (KeepsMain.owe hk)) hk)
  · obtain ⟨w, hw⟩ := reportOn_stalePlace (t := t) (g := none) h; rw [hw]; exact mainOut_refuse hk
  · rcases reportOn_later (t := t) (g := none) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]; exact mainOut_refuseSpent hk
    · rw [hw]; exact mainOut_refuse hk
  · obtain ⟨st, hR, hout⟩ := report_rfinishes (t := t) h
    rw [hout]
    exact mainOut_of (KeepsMain.settleAttestations
      (rreach_main hc hm (C5Frames.taskIndex_found (OfTask.bools h.1.1.1).2.1).1 hR))

theorem mainOut_report (s : State) (t : Core.Time) (r : Report) (hc : Rows.Contract s) (hm : MergeContract s) :
    MainOut s (report s t r) := by
  have h : KeepsMain { s, effects := [], «at» := t } { s, effects := [], «at» := t } := KeepsMain.refl_of hc hm
  have hMember (ti : Nat) (m : Int64) :
      MainOut s (afterMemberReport (reportOn (memberStart s t ti m) r) ti
        (s.tasks.getD ti default).«at» s.agentWaiters).out := by
    let X := reportOn (memberStart s t ti m) r
    let A := afterTake X ti (s.tasks.getD ti default).«at»
    have ha : KeepsMain { s, effects := [], «at» := t } A :=
      h.ofMemberFrame (memberReport_afterTake s t r ti m).1
    have hs : ∀ id p, KeepsMain { s, effects := [], «at» := t } (settleGroup (forgetMember A id p) ti s.agentWaiters) :=
      fun id p => KeepsMain.settleGroup (ha.same (forgetMember_tasks A id p))
    change MainOut s (afterMemberReport X ti (s.tasks.getD ti default).«at» s.agentWaiters).out
    rw [afterMemberReport_eq]
    split
    · exact mainOut_of (KeepsMain.settleAttestations (kmn_ite (hs _ _) ha))
    · exact mainOut_of (kmn_ite (hs _ _) ha)
  refine report_by_member (MainOut s) (fun _ => mainOut_reportOn s t r hc hm) ?_ (fun ti m _ _ _ => hMember ti m)
  intro ti m hplace h0 _
  unfold lateMember
  dsimp only
  rw [reportMember_place hplace h0]
  split
  · exact mainOut_reportOn s t r hc hm
  · split
    · exact hMember ti m
    · exact mainOut_refuse h

/-- What a move of the task an own pull request's event names reads: it stands at its implementation step. -/
theorem impl_facts {T : Task} {b : Bool} (h : ¬(!b || standing T != Implementing) = true) :
    (stepAt T T.«at»).2 = true ∧ (stepAt T T.«at»).1.phase ≠ Merging := by
  have e : standing T = Implementing := by
    simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq, not_or, Decidable.not_not] at h
    exact h.2
  refine ⟨MergedNeverBack.stepAt_ok_of_standing e (by decide) (by decide) (by decide) (by decide) (by decide), ?_⟩
  rw [phase_of_standing e (by unfold StepPhaseOf; decide)]
  decide

theorem mainOut_pullRequestEvent (s : State) (t : Core.Time) (p : PullRequestEvent) (hc : Rows.Contract s)
    (hm : MergeContract s) : MainOut s (pullRequestEvent s t p) := by
  have ha : KeepsMain { s, effects := [], «at» := t }
      { s := { s with pullRequest := p.pullRequest }, effects := [], «at» := t } :=
    KeepsMain.mk (KeepsMain.refl_of (X := { s, effects := [], «at» := t }) hc hm) rfl
  unfold pullRequestEvent
  simp (config := { zeta := false, zetaHave := false }) only [↓zetaData, ↓pairMatch, ite_app, ite_app2, Id.run_pure,
    Id.run_bind]
  repeat' split
  all_goals first
    | exact mainOut_same hc hm []
    | exact ⟨_, rfl, ha⟩
    | (refine mainOut_of (t := t) ?_
       first
         | (obtain ⟨hi, hg, _⟩ := groupEvent_parts (show groupEvent s p = true from ‹_›)
            exact KeepsMain.releaseGroupImplementation ha hi hg)
         | skip
       repeat' kmn_step)
  all_goals first
    | assumption
    | exact (impl_facts ‹_›).1
    | exact (impl_facts ‹_›).2
    | exact (C5Frames.taskIndex_found (l := s.tasks) (id := p.task) (by simp_all)).1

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
         repeat' kmn_step
         all_goals assumption)

/-- An `AwaitAgent` changes nothing, owes its start at once (`enterReady`), holds it in a wait (`waitAgent`), or, at a
task in a group, hands it to the members the group has not started (`handGroup`): `AwaitAgentRepeat.awaitAgent_cases`.
-/
theorem mainOut_awaitAgent (s : State) (t : Core.Time) (start : Owe) (hc : Rows.Contract s) (hm : MergeContract s) :
    MainOut s (awaitAgent s t start) := by
  have hk : KeepsMain { s, effects := [], «at» := t } { s, effects := [], «at» := t } :=
    KeepsMain.refl_of (X := { s, effects := [], «at» := t }) hc hm
  have hE : ∀ ti, taskIndex s.tasks start.task = (ti, true) →
      EnterMain { s, effects := [], «at» := t } (s.tasks.getD ti default) := fun ti hti => by
    have h := KeepsMain.fresh_id hk start.task
    rwa [hti] at h
  rcases AwaitAgentRepeat.awaitAgent_cases s t start with h | ⟨ti, stp, hT, -, -, -, h⟩ |
      ⟨ti, stp, since, hT, -, -, h⟩ | ⟨ti, stp, -, hg, h⟩ <;> rw [h]
  · exact mainOut_same hc hm []
  · exact mainOut_of (KeepsMain.clearOwedHandOffWait
      (KeepsMain.mk (KeepsMain.enterReady hk (hE ti hT.1)) rfl))
  · exact mainOut_of (KeepsMain.waitAgent (KeepsMain.forgetRunningAgent (KeepsMain.mootOwed hk)) (hE ti hT.1))
  · exact mainOut_of (KeepsMain.handGroup hk (isStepPlace_of_grouped hg))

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
    exact mainOut_pullRequestEvent _ _ _ hc hm
  by_cases h4 : (e.kind == EventAgentAvailable) = true
  · simp only [h1, h2, h3, h4, Bool.false_eq_true, ↓reduceIte]
    exact mainOut_agentAvailable _ _ _ _ hc hm
  by_cases h7 : (e.kind == EventAwaitAgent) = true
  · simp only [h1, h2, h3, h4, h7, Bool.false_eq_true, ↓reduceIte]
    exact mainOut_awaitAgent _ _ _ hc hm
  by_cases h8 : (e.kind == EventSettle) = true
  · simp only [h1, h2, h3, h4, h7, h8, Bool.false_eq_true, ↓reduceIte]
    unfold settle
    exact mainOut_of (KeepsMain.returnLacking (KeepsMain.joinCarried
      (KeepsMain.releaseHeldRetro (KeepsMain.endOverRuns (KeepsMain.settleAttestations
        (KeepsMain.releaseVerifying (hk e.«at»)))))))
  by_cases h9 : (e.kind == EventSettleStart) = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, Bool.false_eq_true, ↓reduceIte]
    unfold settleStart
    exact mainOut_of (KeepsMain.endOverRuns (hk e.«at»))
  by_cases h6 : (e.kind == EventWorkPoint && e.point.kind == "start") = true
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact mainOut_agentAvailable _ _ _ _ hc hm
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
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
