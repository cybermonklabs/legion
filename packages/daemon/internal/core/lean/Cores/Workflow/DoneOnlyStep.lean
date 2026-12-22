import Cores.Workflow.DoneOnlyWalk

/-!
# Over every step: a task is made done only through the settle of the attestations

LEGION's decision of 2026-12-16 16:46Z (INFRA-3570): a revoked input "becomes done again only as any task does, through
`finishAttested`". `done_only_through_attestation` states it over every event of the copy's `step`, from every state
with distinct task ids on a plan that attests: a task that does not merge, done in the output and not done in the
input, holds a pass from every attester that reads it, in the output's evidence, at the task's passed head in the
output and read at a head of the attester's (`AttestedByAll`, the passes the gate of the settle reads): guarantee 7a(1)
of INFRA-3570's plan, CHECK's assumption DK-6.

The proof: before a step makes any task done it may write evidence (`keepAttestations` in rule 17, a reviewer's
approval or rejection in `settleRound`), and it makes no task done that does not merge (`NoNew`); from there every
function keeps `KeepsDone` (`DoneOnlyWalk.lean`), whose only maker of done tasks is the settle's finish, through its
gate (`KeepsDone.finishPass`), and whose only writer of a passed head (`passAttested`) is a move of a task that no gate
of the walk made done. An ordinary report uses `C5Reach.ReachAt`. A member's report can write evidence from that
member's view but cannot change a task's state before `afterMemberReport` restores the group's place. The group's
settle then uses the same walk as a move of an ordinary task.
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
in `x` that is not done in `s` merges, or the plan does not attest, or every attester reading it holds a pass for it
in `x`'s evidence at its passed head in `x` (`AttestedAtHead`). -/
def DoneSince (s : State) (x : Stepping) : Prop :=
  x.s.attests = s.attests ∧ x.s.tasks.map shape = s.tasks.map shape ∧
    ∀ i, (x.s.tasks.getD i default).state = TaskDone →
      (s.tasks.getD i default).state = TaskDone ∨ merges (x.s.tasks.getD i default) = true ∨ s.attests = false ∨
        AttestedAtHead x.s (x.s.tasks.getD i default).id (x.s.tasks.getD i default).passedHead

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
its done tasks are the reference's, merge, or were made done by the gate at their passed head. -/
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
  · exact Or.inr (Or.inr (Or.inr (attested_congr hk.2.1.symm hk.shapes.symm hk.2.2.1.symm h1)))

/-- What a step reaches before the settle: a stepping the walk reached from one that makes no task done that does not
merge. -/
def Reached (s : State) (st : Stepping) : Prop := ∃ a, NoNew s a ∧ KeepsDone a st

theorem NoNew.reached {s : State} {x : Stepping} (h : NoNew s x) : Reached s x := ⟨x, h, h.toKeeps⟩

end DoneOnly

namespace DoneOnly

private theorem reachG_attests {s : State} {t : Core.Time} {r : Report} {g : GroupTake} {x : Stepping}
    (h : C5Reach.ReachG s t r (some g) x) : x.s.attests = s.attests := by
  induction h with
  | pre hp => exact hp.pre.kept.2.1
  | moveOn c n w hp =>
    rw [moveOn_group _ _ _ _ _ hp.group]
    exact hp.pre.kept.2.1
  | returnWork c reason n w hp =>
    rw [returnWork_group _ _ _ _ _ _ _ hp.group]
    exact hp.pre.kept.2.1
  | @settleRound z row before at_ c n w hp =>
    let T := z.s.tasks.getD (Case.index s r) default
    have hR := (rejectedAttestation_shape z T row).1.2
    have hA := (approveAttestation_shape z T row).1.2
    have hrg := C5Reach.rejectedAttestation_group z T row
    have hag := C5Reach.approveAttestation_group z T row
    unfold settleRound stuckRound
    dsimp only [Id.run, pure, bind]
    repeat' split
    all_goals first
      | (rw [returnWork_group _ _ _ _ _ _ _ (hrg.trans hp.group), hR]; exact hp.pre.kept.2.1)
      | (rw [moveOn_group _ _ _ _ _ (hag.trans hp.group), hA]; exact hp.pre.kept.2.1)
      | (simp only [openRound, tellRejection, tellReviewerOnce, tellStuckMergeState, hR, hA, emit, Id.run,
          pure, bind]; repeat' split; all_goals exact hp.pre.kept.2.1)
  | plain f _ _ ih => exact ih
  | ite _ _ iha ihb => split <;> assumption

/-- A member's report changes neither its plan nor its tasks, except for the join fields of the task it reads. -/
theorem reportOn_member_frame (s : State) (t : Core.Time) (r : Report) (g : GroupTake)
    (hFresh : g.returnTo = 0) :
    let out := reportOn { s, effects := [], «at» := t, group := some g } r
    C5Reach.JoinFrame s.tasks out.s.tasks ∧ out.s.attests = s.attests := by
  dsimp only
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [reportOn_invalidReturnTo_fin h]
    exact ⟨rfl, rfl⟩
  · obtain ⟨code, w, hw⟩ := servesNoRun_shape_on (s := s) (t := t) (g := some g)
      (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [reportOn_noRun_fin h, hw]
    exact ⟨rfl, rfl⟩
  · obtain ⟨w, hw⟩ := reportOn_stale_fin (t := t) (g := some g) h
    rw [hw]
    exact ⟨rfl, rfl⟩
  · obtain ⟨code, w, hw⟩ := reportOn_noTask_fin (t := t) (g := some g) h
    rw [hw]
    exact ⟨rfl, rfl⟩
  · obtain ⟨w, hw⟩ := reportOn_author_fin (t := t) (g := some g) h
    rw [hw]
    exact ⟨rfl, rfl⟩
  · obtain ⟨w, hw⟩ := reportOn_superseded_fin (t := t) (g := some g) h
    rw [hw]
    exact ⟨rfl, rfl⟩
  · obtain ⟨code, w, hw⟩ := reportOn_ahead_fin (t := t) (g := some g) h
    rw [hw]
    exact ⟨rfl, rfl⟩
  · obtain ⟨w, hw⟩ := reportOn_behind_fin (t := t) (g := some g) h
    rw [hw]
    split
    · split <;> exact ⟨rfl, rfl⟩
    · exact ⟨rfl, rfl⟩
  · obtain ⟨w, hw⟩ := reportOn_stalePlace_fin (t := t) (g := some g) h
    rw [hw]
    exact ⟨rfl, rfl⟩
  · rcases reportOn_later_fin (t := t) (g := some g) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩ <;>
      rw [hw] <;> exact ⟨rfl, rfl⟩
  · obtain ⟨x, hR, hx⟩ := C5Reach.reportOn_takenG (t := t) g h
    rw [hx]
    exact ⟨C5Reach.ReachG.tasks ⟨g, rfl, Or.inl hFresh⟩ hR, reachG_attests hR⟩

/-- The task with its join and group records erased. -/
def withoutMemberWrite (t : Task) : Task :=
  { C5Reach.strip t with groupTaken := [], groupReturnTo := 0 }

private theorem withoutMemberWrite_after (t : Task) (g : GroupTake) (first : Int64) :
    withoutMemberWrite (memberTaskAfter t g first) = { withoutMemberWrite t with «at» := first } := by
  unfold memberTaskAfter
  dsimp only
  split
  · split
    · split <;> rfl
    · rfl
  · rfl

/-- Restoring the place in a member's view leaves every task unchanged except for its join and group records. -/
theorem memberReport_afterTake (s : State) (t : Core.Time) (r : Report) (ti : Nat) (m : Int64) :
    let out := reportOn (memberStart s t ti m) r
    let back := afterTake out ti (s.tasks.getD ti default).«at»
    back.s.tasks.map withoutMemberWrite = s.tasks.map withoutMemberWrite ∧ back.s.attests = s.attests := by
  let X := reportOn (memberStart s t ti m) r
  have hf : C5Reach.JoinFrame (memberStart s t ti m).s.tasks X.s.tasks ∧ X.s.attests = s.attests :=
    reportOn_member_frame (memberStart s t ti m).s t r { place := m } rfl
  refine ⟨?_, hf.2⟩
  change (afterTake X ti (s.tasks.getD ti default).«at»).s.tasks.map withoutMemberWrite = _
  have hmap : X.s.tasks.map withoutMemberWrite =
      (putTask s.tasks ti (memberView (s.tasks.getD ti default) m)).map withoutMemberWrite := by
    have h := congrArg (List.map fun u : Task => { u with groupTaken := [], groupReturnTo := 0 }) hf.1
    simpa only [List.map_map, Function.comp_def, withoutMemberWrite] using h
  rw [afterTake_tasks]
  simp only [putTask, List.map_set, hmap, List.set_set]
  by_cases hti : ti < s.tasks.length
  · have hget : (putTask s.tasks ti (memberView (s.tasks.getD ti default) m)).getD ti default =
        memberView (s.tasks.getD ti default) m := by
      rw [putTask, List.getD_eq_getElem?_getD, List.getElem?_set_self hti, Option.getD_some]
    have hval : withoutMemberWrite (X.s.tasks.getD ti default) =
        withoutMemberWrite (memberView (s.tasks.getD ti default) m) := by
      have h := congrArg (fun u : Task => { u with groupTaken := [], groupReturnTo := 0 }) (hf.1.getD ti)
      rw [show (memberStart s t ti m).s.tasks = putTask s.tasks ti (memberView (s.tasks.getD ti default) m)
        from rfl, hget] at h
      exact h
    rw [withoutMemberWrite_after, hval]
    change (s.tasks.map withoutMemberWrite).set ti (withoutMemberWrite (s.tasks.getD ti default)) =
      s.tasks.map withoutMemberWrite
    rw [← List.map_set, C5Frames.set_getD_self]
  · exact List.set_eq_of_length_le (by simpa only [List.length_map] using Nat.le_of_not_gt hti)

theorem withoutMemberWrite_getD {a b : List Task} (h : a.map withoutMemberWrite = b.map withoutMemberWrite)
    (i : Nat) : withoutMemberWrite (a.getD i default) = withoutMemberWrite (b.getD i default) := by
  have h' := congrArg (fun l => l[i]?) h
  simp only [List.getElem?_map] at h'
  rw [List.getD_eq_getElem?_getD, List.getD_eq_getElem?_getD]
  cases ha : a[i]? <;> cases hb : b[i]? <;> simp_all

theorem startWaitingMembers_same (x : Stepping) (ti : Nat)
    (hg : grouped (x.s.tasks.getD ti default) = true) (inputWaiters : List AgentWaiter) :
    (startWaitingMembers x ti inputWaiters).s.tasks = x.s.tasks ∧
      (startWaitingMembers x ti inputWaiters).s.attests = x.s.attests := by
  refine startWaitingMembers_inv (inputWaiters := inputWaiters) (fun y => y.s.tasks = x.s.tasks ∧ y.s.attests = x.s.attests)
    ⟨rfl, rfl⟩ fun y i hy _ _ hp _ _ => ?_
  have hm : (stepAt (y.s.tasks.getD ti default) (y.s.agentWaiters.getD i default).place).1.phase ≠ Merging := by
    rw [hy.1]
    exact (isStepPlace_eq_true (mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hp)).2.2
  unfold startMemberWait
  dsimp only
  rw [Rows.enterReady_tasks_eq _ _ _ _ _ _ _ _ _ _ hm, enterReady_attests]
  exact hy

theorem endGroupRuns_attests (x : Stepping) (T : Task) (reports : List MemberReport) (carried : MemberReport)
    (target : Int64) : (endGroupRuns x T reports carried target).1.s.attests = x.s.attests := by
  have h : ∀ (l : List MemberReport) (acc : Stepping × Notice × StepRecord),
      (endGroupRunsLoop T carried target l acc).1.s.attests = acc.1.s.attests := by
    intro l
    induction l with
    | nil => exact fun _ => rfl
    | cons m ms ih =>
      rintro ⟨y, n, w⟩
      simp only [endGroupRunsLoop]
      split
      · rw [ih]
        split
        · rfl
        · exact tellEnded_attests _ _
      · rw [ih, emit_attests]
        split
        · rfl
        · exact tellEnded_attests _ _
  exact h reports (x, default, default)

theorem rerunMembers_same (x : Stepping) (ti : Nat) (stale : List MemberReport) (head : String)
    (hg : grouped (x.s.tasks.getD ti default) = true) :
    let T := x.s.tasks.getD ti default
    let out := rerunMembers x ti ((groupOf T).map (readMember x T)) stale head
    out.s.tasks.map withoutMemberWrite = x.s.tasks.map withoutMemberWrite ∧ out.s.attests = x.s.attests := by
  let T := x.s.tasks.getD ti default
  have hent : ∀ (rs : List (MemberReport × String)) (y : Stepping), (y.s.tasks.getD ti default).line = T.line →
      (∀ z ∈ rs, z.1.place ∈ groupOf T) →
      (rerunEach y ti rs).s.tasks = y.s.tasks ∧ (rerunEach y ti rs).s.attests = y.s.attests := by
    intro rs
    induction rs with
    | nil => exact fun _ _ _ => ⟨rfl, rfl⟩
    | cons z rs ih =>
      obtain ⟨m, reason⟩ := z
      intro y hl hm
      have hsp : isStepPlace (y.s.tasks.getD ti default) m.place = true := by
        rw [isStepPlace_congr hl]
        exact mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) (hm _ List.mem_cons_self)
      have ht := Rows.enterMember_tasks y (y.s.tasks.getD ti default) m.place false default reason default false
        default hsp
      obtain ⟨hts, hta⟩ := ih _ (by rw [ht]; exact hl) (fun z hz => hm z (List.mem_cons_of_mem _ hz))
      exact ⟨hts.trans ht, hta.trans (enterMember_attests _ _ _ _ _ _ _ _ _)⟩
  have hend : ∀ (rs : List OpenRun) (y : Stepping), (rs.foldl endRunStopped y).s.attests = y.s.attests := by
    intro rs
    induction rs with
    | nil => exact fun _ => rfl
    | cons r rs ih =>
      intro y
      rw [List.foldl_cons, ih]
      unfold endRunStopped
      rw [emit_attests]
      split
      · exact mootOwed_attests _ _ _
      · rfl
  have key : ∀ (rs : List (MemberReport × String)) (clears : Bool),
      (∀ z ∈ rs, z.1.place ∈ groupOf T) →
      let y := endRerunRuns { x with s.tasks := putTask x.s.tasks ti (rerunTask T rs clears) } T.id rs
      (rerunEach y ti rs).s.tasks.map withoutMemberWrite = x.s.tasks.map withoutMemberWrite ∧
        (rerunEach y ti rs).s.attests = x.s.attests := by
    intro rs clears hr y
    have hy := endRerunRuns_tasks { x with s.tasks := putTask x.s.tasks ti (rerunTask T rs clears) } T.id rs
    have hl : (y.s.tasks.getD ti default).line = T.line := by
      rw [show y.s.tasks = putTask x.s.tasks ti (rerunTask T rs clears) from hy]
      by_cases hi : ti < x.s.tasks.length
      · rw [putTask, List.getD_eq_getElem?_getD, List.getElem?_set_self hi, Option.getD_some]
        rfl
      · rw [putTask, List.set_eq_of_length_le (Nat.le_of_not_gt hi)]
    obtain ⟨ht, ha⟩ := hent rs y hl hr
    refine ⟨?_, ha.trans ?_⟩
    · rw [ht, show y.s.tasks = putTask x.s.tasks ti (rerunTask T rs clears) from hy]
      simp only [putTask, List.map_set, show withoutMemberWrite (rerunTask T rs clears) = withoutMemberWrite T from rfl]
      rw [← List.map_set, C5Frames.set_getD_self]
    · exact hend _ _
  unfold rerunMembers
  dsimp only
  refine key _ _ fun z hz => ?_
  obtain ⟨p, hp, he⟩ := List.mem_map.1 (rerunsOf_mem hz)
  rw [← he, readMember_place]
  exact hp

/-- A pull request reads a member at its own place under a fresh take. -/
abbrev releaseMemberView (x : Stepping) (ti : Nat) (place : Int64) : Stepping :=
  { x with s.tasks := putTask x.s.tasks ti (memberView (x.s.tasks.getD ti default) place),
    group := some { place } }

theorem releaseMemberView_task (x : Stepping) {ti : Nat} {place : Int64} (hti : ti < x.s.tasks.length) :
    (releaseMemberView x ti place).s.tasks.getD ti default =
      memberView (x.s.tasks.getD ti default) place := by
  simp only [releaseMemberView, putTask, List.getD_eq_getElem?_getD, List.getElem?_set_self hti, Option.getD_some]

/-- The release does not change the member's state or wait. If it takes no report, restoring the lead keeps all tasks. -/
theorem releaseMember_frame (x : Stepping) {ti : Nat} {place : Int64} (tells : Bool)
    (hti : ti < x.s.tasks.length) (hp : isStepPlace (x.s.tasks.getD ti default) place = true) :
    let R := releaseImplementation (releaseMemberView x ti place) ti tells
    let T := x.s.tasks.getD ti default
    ((R.s.tasks.getD ti default).state = T.state ∧ (R.s.tasks.getD ti default).wait = T.wait) ∧
      (R.group.getD { place := 0 }).settle = false ∧
      ((R.group.getD { place := 0 }).reported = false →
        ∀ inputWaiters, (afterMemberReport R ti T.«at» inputWaiters).s.tasks = x.s.tasks) := by
  let V := releaseMemberView x ti place
  let R := releaseImplementation V ti tells
  have hV : V.s.tasks.getD ti default = memberView (x.s.tasks.getD ti default) place :=
    releaseMemberView_task x hti
  have hL : ti < V.s.tasks.length := by simpa only [V, releaseMemberView, putTask, List.length_set] using hti
  have hStep : isStepPlace (V.s.tasks.getD ti default) (V.s.tasks.getD ti default).«at» = true := by
    rw [hV]
    exact hp
  have hr := releaseImplementation_member_frame V ti tells { place } rfl hStep
  change _ ∧ (R.group.getD { place := 0 }).settle = false ∧ _
  rcases hr with ⟨ht, hg | hg⟩ | ⟨head, ht, hg⟩
  · refine ⟨⟨?_, ?_⟩, by simp only [hg, Option.getD_some], fun _ inputWaiters => ?_⟩
    · simp only [ht, hV, memberView]
    · simp only [ht, hV, memberView]
    · rw [afterMemberReport_eq, hg]
      simp only [Option.getD_some, Bool.false_eq_true, ↓reduceIte, afterTake_tasks, ht, hV,
        memberTaskAfter, memberView, V, releaseMemberView, putTask, List.set_set, C5Frames.set_getD_self]
  · refine ⟨⟨?_, ?_⟩, by simp only [hg, Option.getD_some], fun hn => ?_⟩
    · simp only [ht, hV, memberView]
    · simp only [ht, hV, memberView]
    · rw [hg] at hn
      exact absurd hn (by decide)
  · have hget : R.s.tasks.getD ti default =
        { V.s.tasks.getD ti default with passedHead := head, passedHeadOnMain :=
          (V.s.tasks.getD ti default).passedHeadOnMain && head == (V.s.tasks.getD ti default).passedHead } := by
      rw [ht, putTask, List.getD_eq_getElem?_getD, List.getElem?_set_self hL, Option.getD_some]
    refine ⟨⟨?_, ?_⟩, by simp only [hg, Option.getD_some], fun hn => ?_⟩
    · simp only [hget, hV, memberView]
    · simp only [hget, hV, memberView]
    · rw [hg] at hn
      exact absurd hn (by decide)

/-- Each release preserves the walk. Only the release that takes a report can change the tasks before the final
group settle, and that release ends the member loop. -/
theorem releaseGroupImplementation_inv (P : Stepping → Prop) {x : Stepping} {ti : Nat} {tells : Bool}
    {inputWaiters : List AgentWaiter} (hx : P x) (hti : ti < x.s.tasks.length)
    (hg : grouped (x.s.tasks.getD ti default) = true)
    (hSettle : ∀ b, P b → P (settleGroup b ti inputWaiters))
    (hMember : ∀ (b : Stepping) (place : Int64), P b → b.s.tasks = x.s.tasks →
      isStepPlace (b.s.tasks.getD ti default) place = true →
      (b.s.tasks.getD ti default).wait = "" →
      P (afterMemberReport (releaseImplementation (releaseMemberView b ti place) ti tells) ti
        (x.s.tasks.getD ti default).«at» inputWaiters)) :
    P (releaseGroupImplementation x ti tells inputWaiters) := by
  let T := x.s.tasks.getD ti default
  have loop : ∀ (ps : List Int64) (b : Stepping), P b → b.s.tasks = x.s.tasks →
      (∀ p ∈ ps, p ∈ groupOf T) → T.wait = "" → P (releaseGroupMembers T ti tells inputWaiters ps b) := by
    intro ps
    induction ps with
    | nil => exact fun b hb _ _ _ => hSettle b hb
    | cons p ps ih =>
      intro b hb he hp hw
      have htail : ∀ q ∈ ps, q ∈ groupOf T := fun q hq => hp q (List.mem_cons_of_mem _ hq)
      have hStep : isStepPlace (b.s.tasks.getD ti default) p = true := by
        rw [he]
        exact mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) (hp p List.mem_cons_self)
      simp only [Workflow.releaseGroupMembers]
      split
      · have hR := hMember b p hb he hStep (by rw [he]; exact hw)
        split
        · exact hR
        · rename_i hn
          have hf := (releaseMember_frame b tells (by rw [he]; exact hti) hStep).2.2
          have hfalse : ((releaseImplementation (releaseMemberView b ti p) ti tells).group.getD
              { place := 0 }).reported = false := Bool.eq_false_iff.mpr hn
          have hEq := (hf hfalse inputWaiters).trans he
          rw [he] at hEq
          exact ih _ hR hEq htail hw
      · exact ih b hb he htail hw
  unfold Workflow.releaseGroupImplementation
  dsimp only
  split
  · rename_i hw
    exact loop _ x hx rfl (fun _ hp => hp) (beq_iff_eq.mp hw)
  · exact hSettle x hx

theorem groupEvent_parts {s : State} {p : PullRequestEvent} (h : groupEvent s p = true) :
    let ti := (taskIndex s.tasks p.task).1
    ti < s.tasks.length ∧ grouped (s.tasks.getD ti default) = true ∧
      (s.tasks.getD ti default).state = TaskRunning := by
  simp only [groupEvent, Bool.and_eq_true, beq_iff_eq] at h
  exact ⟨(C5Frames.taskIndex_found h.1.1.1).1, h.2, h.1.2⟩

theorem memberTaskAfter_doneFields (T : Task) (g : GroupTake) (first : Int64) :
    shape (memberTaskAfter T g first) = shape T ∧
      (memberTaskAfter T g first).state = T.state ∧ (memberTaskAfter T g first).passedHead = T.passedHead := by
  unfold memberTaskAfter
  dsimp only
  repeat' split
  all_goals exact ⟨rfl, rfl, rfl⟩


end DoneOnly

/-- A group's hand-off to its members (`handMembers`), each at a step place of the task at `ti`: each member's entry
keeps the walk (`KeepsDone.enterMember`, no member is a merge) and writes no task (`Rows.enterMember_tasks`). -/
theorem KeepsDone.handMembers {a : Stepping} {ti : Nat} {start : Owe} :
    ∀ (ps : List Int64) (x : Stepping), KeepsDone a x →
      (∀ p ∈ ps, isStepPlace (x.s.tasks.getD ti default) p = true) → KeepsDone a (handMembers ti start ps x)
  | [], _, h, _ => h
  | p :: ps, x, h, hsp => by
    simp only [Workflow.handMembers]
    split
    · exact KeepsDone.handMembers ps x h fun q hq => hsp q (List.mem_cons_of_mem _ hq)
    · have hm := Rows.enterMember_tasks x (x.s.tasks.getD ti default) p start.movedBack start.report start.reason
        default true start.failed (hsp p List.mem_cons_self)
      refine KeepsDone.handMembers ps _
        (KeepsDone.enterMember h (isStepPlace_eq_true (hsp p List.mem_cons_self)).2.2) ?_
      rw [hm]
      exact fun q hq => hsp q (List.mem_cons_of_mem _ hq)

private theorem KeepsDone.clearOwedHandOffWait {a x : Stepping} {ti from_ : Nat} (h : KeepsDone a x) :
    KeepsDone a (clearOwedHandOffWait x ti from_) := by
  unfold Workflow.clearOwedHandOffWait
  dsimp only
  split
  · exact KeepsDone.put h rfl rfl rfl (TaskOK.congr (h.task ti) rfl rfl rfl)
  · exact h

/-- A group's hand-off (`handGroup`) of a task that stands at a step place: its members' entries. -/
theorem KeepsDone.handGroup {a x : Stepping} {ti : Nat} {start : Owe} (h : KeepsDone a x)
    (hsp : isStepPlace (x.s.tasks.getD ti default) (x.s.tasks.getD ti default).«at» = true) :
    KeepsDone a (handGroup x ti start) := by
  let t := x.s.tasks.getD ti default
  let pre := handGroupPreflight x t (groupOf t)
  have hp := (HandGroup.handGroupPreflight_retires x t (groupOf t)).state
  have ht : pre.s.tasks = x.s.tasks := by simpa only using congrArg State.tasks hp
  have he : pre.s.evidence = x.s.evidence := by simpa only using congrArg State.evidence hp
  have ha : pre.s.attests = x.s.attests := by simpa only using congrArg State.attests hp
  have key : ∀ (start' : Owe) (cy : List GroupReport),
      KeepsDone a (handMembers ti start' (groupOf t) { pre with carry := cy }) := by
    intro _ _
    apply KeepsDone.handMembers _ _ (KeepsDone.mk h ht he ha)
    change ∀ p ∈ groupOf t, isStepPlace (pre.s.tasks.getD ti default) p = true
    rw [ht]
    exact fun p hp => mem_groupOf_isStepPlace hsp hp
  unfold Workflow.handGroup
  dsimp only
  exact KeepsDone.clearOwedHandOffWait (KeepsDone.mk (key _ _) rfl rfl rfl)

theorem KeepsDone.startMemberWait {a x : Stepping} {ti i : Nat} (h : KeepsDone a x)
    (hm : memberStanding (x.s.tasks.getD ti default) (x.s.agentWaiters.getD i default).place = true) :
    KeepsDone a (startMemberWait x ti i) := by
  obtain ⟨-, -, hg, hp⟩ := memberStanding_parts hm
  have hph := (isStepPlace_eq_true (mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hp)).2.2
  unfold Workflow.startMemberWait
  exact KeepsDone.enterReady_step (KeepsDone.mk (KeepsDone.removeAgentWait (KeepsDone.emit h)) rfl rfl rfl) hph

private theorem KeepsDone.startWaitingMembers {a x : Stepping} {ti : Nat} {inputWaiters : List AgentWaiter}
    (h : KeepsDone a x) (hg : grouped (x.s.tasks.getD ti default) = true) :
    KeepsDone a (startWaitingMembers x ti inputWaiters) := by
  refine (startWaitingMembers_inv (inputWaiters := inputWaiters)
    (fun y => KeepsDone a y ∧ y.s.tasks = x.s.tasks) ⟨h, rfl⟩ ?_).1
  intro y i hy _ _ hp _ _
  have hph : (stepAt (y.s.tasks.getD ti default) (y.s.agentWaiters.getD i default).place).1.phase ≠ Merging := by
    rw [hy.2]
    exact (isStepPlace_eq_true (mem_groupOf_isStepPlace (isStepPlace_of_grouped hg) hp)).2.2
  unfold Workflow.startMemberWait
  refine ⟨KeepsDone.enterReady_step (KeepsDone.mk (KeepsDone.removeAgentWait (KeepsDone.emit hy.1)) rfl rfl rfl) hph, ?_⟩
  dsimp only
  rw [Rows.enterReady_tasks_eq _ _ _ _ _ _ _ _ _ _ hph]
  exact hy.2

private theorem KeepsDone.enterGroupAgain {a x : Stepping} {ti : Nat} {p : Int64} (h : KeepsDone a x)
    (hti : ti < x.s.tasks.length) : KeepsDone a (enterGroupAgain x ti p) := by
  unfold Workflow.enterGroupAgain
  exact KeepsDone.enter
    (KeepsDone.put (KeepsDone.mootOwed h) rfl rfl rfl (TaskOK.congr (h.task ti) rfl rfl rfl)) (h.fresh_at hti)

private theorem KeepsDone.enterRerun {a x : Stepping} {ti : Nat} {p : Int64} {reason : String}
    (h : KeepsDone a x) (hti : ti < x.s.tasks.length) :
    KeepsDone a (enterMember x (x.s.tasks.getD ti default) p false default reason default false default) := by
  by_cases hm : (stepAt (x.s.tasks.getD ti default) p).1.phase = Merging
  · rw [Rows.EnterExact.enterMember_cases]
    split
    · rename_i ha
      exact absurd (hm.symm.trans (beq_iff_eq.mp ha)) (by decide : Merging ≠ Accepting)
    · split
      · unfold Rows.EnterExact.memberBusyBlock
        dsimp only
        exact KeepsDone.tellEnded (KeepsDone.waitMember (KeepsDone.mootOwed
          (by
            obtain ⟨rs, e⟩ := Rows.EnterExact.rowsIf_eq x (memberView (x.s.tasks.getD ti default) p)
              (stepAt (x.s.tasks.getD ti default) p).1
            rw [e]
            exact KeepsDone.mk h rfl rfl rfl)))
      · exact KeepsDone.enterReady h (h.fresh_at hti)
  · exact KeepsDone.enterMember h hm

private theorem KeepsDone.rerunMembers {a x : Stepping} {ti : Nat} {reports stale : List MemberReport} {head : String}
    (h : KeepsDone a x) (hti : ti < x.s.tasks.length) : KeepsDone a (rerunMembers x ti reports stale head) := by
  have hstop : ∀ (rs : List OpenRun) (z : Stepping), KeepsDone a z → KeepsDone a (rs.foldl endRunStopped z) := by
    intro rs
    induction rs with
    | nil => exact fun _ hz => hz
    | cons r rs ih =>
      intro z hz
      apply ih
      unfold endRunStopped
      exact KeepsDone.emit (kd_ite (KeepsDone.mootOwed hz) hz)
  have hrerun : ∀ (ms : List (MemberReport × String)) (z : Stepping),
      KeepsDone a z → KeepsDone a (rerunEach z ti ms) := by
    intro ms
    induction ms with
    | nil => exact fun _ hz => hz
    | cons m ms ih =>
      obtain ⟨m, reason⟩ := m
      intro z hz
      exact ih _ (KeepsDone.enterRerun hz (by rw [hz.2.2.2.1, ← h.2.2.2.1]; exact hti))
  unfold Workflow.rerunMembers endRerunRuns
  exact hrerun _ _ (KeepsDone.mk
    (hstop _ _ (KeepsDone.put h rfl rfl rfl (h.task ti))) rfl rfl rfl)

private theorem KeepsDone.endGroupRuns {a x : Stepping} {T : Task} {reports : List MemberReport}
    {carried : MemberReport} {target : Int64} (h : KeepsDone a x) :
    KeepsDone a (endGroupRuns x T reports carried target).1 := by
  have hk : ∀ (rs : List MemberReport) (acc : Stepping × Notice × StepRecord), KeepsDone a acc.1 →
      KeepsDone a (endGroupRunsLoop T carried target rs acc).1 := by
    intro rs
    induction rs with
    | nil => exact fun _ hx => hx
    | cons m ms ih =>
      rintro ⟨x, n, w⟩ hx
      simp only [endGroupRunsLoop]
      have ht : ∀ ended, KeepsDone a (if ms.isEmpty then x else Workflow.tellEnded x ended) :=
        fun _ => kd_ite hx (KeepsDone.tellEnded hx)
      split
      · exact ih _ (ht _)
      · exact ih _ (KeepsDone.emit (ht _))
  exact hk _ _ h

private theorem KeepsDone.returnGroupAttested {a x : Stepping} {ti : Nat} {reports : List MemberReport}
    (h : KeepsDone a x) : KeepsDone a (returnGroupAttested x ti reports).2 := by
  have hhold : ∀ (rs : List MemberReport) (acc : Stepping × Bool × List GroupFailure), KeepsDone a acc.1 →
      KeepsDone a (holdMembersAttested ti rs acc).1 := by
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
          · exact kd_forIn (KeepsDone.waitAttestation hz) fun _ _ _ hk => KeepsDone.tellInputHead hk
      · exact ih _ hz
  have hret : ∀ (task : String) (c : Handoff) (fs : List GroupFailure) (z : Stepping), KeepsDone a z →
      KeepsDone a (fs.foldl (fun y f => returnFailedInput y task f c) z) := by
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
        · exact KeepsDone.waitVerifying hz
      · rw [returnFailedInput_eq _ _ _ _ (Bool.eq_false_iff.mpr hv)]
        exact KeepsDone.returnInputStep hz
  have hend : ∀ (T : Task) (rs : List MemberReport) (z : Stepping), KeepsDone a z → KeepsDone a (endMembersHeld T rs z) := by
    intro T rs
    induction rs with
    | nil => exact fun _ hz => hz
    | cons m ms ih => exact fun z hz => ih _ (KeepsDone.emit hz)
  unfold Workflow.returnGroupAttested
  dsimp only
  split
  · exact h
  · split
    · exact h
    · let R := holdMembersAttested ti reports (x, false, [])
      let task := (x.s.tasks.getD ti default).id
      let c := carriedReport (carriedOf reports true)
      have hh : KeepsDone a R.1 := hhold reports (x, false, []) h
      have hq := hret task c R.2.2 { R.1 with carry := groupReportsOf reports } (KeepsDone.mk hh rfl rfl rfl)
      exact hend _ _ _ (KeepsDone.put (KeepsDone.mk hq rfl rfl rfl) rfl rfl rfl (hq.task ti))

private theorem KeepsDone.returnGroup {a x : Stepping} {ti : Nat} {reports : List MemberReport} (h : KeepsDone a x)
    (hti : ti < x.s.tasks.length) : KeepsDone a (returnGroup x ti reports) := by
  unfold Workflow.returnGroup
  dsimp only
  split
  · unfold tellGroupFailuresOnMain
    refine foldl_cases (KeepsDone a) _ ?_ reports x h
    intro y m hy
    unfold tellGroupFailureOnMain
    dsimp only
    repeat' split
    all_goals first | exact hy | exact KeepsDone.emit (KeepsDone.mk hy rfl rfl rfl)
  split
  · exact KeepsDone.returnGroupAttested h
  · let T := x.s.tasks.getD ti default
    let carried := failedOwn reports (carriedOf reports true)
    let target := groupReturnTarget T (returnPlace (memberView T T.«at») 0) reports
    have he := KeepsDone.endGroupRuns (T := T) (reports := reports) (carried := carried) (target := target) h
    have hf := endGroupRuns_tasks x T reports carried target
    apply KeepsDone.mk (KeepsDone.returnWork (KeepsDone.put he rfl rfl rfl (h.task ti)) ?_) rfl rfl rfl
    simp only [putTask, List.length_set, hf]
    exact hti

private theorem KeepsDone.passGroup {a x : Stepping} {ti : Nat} {reports : List MemberReport} (h : KeepsDone a x)
    (hti : ti < x.s.tasks.length) (hrun : (x.s.tasks.getD ti default).state = TaskRunning) :
    KeepsDone a (passGroup x ti reports) := by
  unfold Workflow.passGroup
  dsimp only
  have he := KeepsDone.endGroupRuns (T := x.s.tasks.getD ti default) (reports := reports)
    (carried := carriedOf reports false) (target := 0) h
  have hf := endGroupRuns_tasks x (x.s.tasks.getD ti default) reports (carriedOf reports false) 0
  apply KeepsDone.mk (KeepsDone.moveOn (KeepsDone.put he rfl rfl rfl (h.task ti)) ?_) rfl rfl rfl
  intro hd
  simp only [putTask, List.getD_eq_getElem?_getD, List.getElem?_set_self (by rw [hf]; exact hti), Option.getD_some,
    hrun] at hd
  exact absurd hd (by decide)

theorem KeepsDone.settleGroup {a x : Stepping} {ti : Nat} {inputWaiters : List AgentWaiter} (h : KeepsDone a x) :
    KeepsDone a (settleGroup x ti inputWaiters) := by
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
      · rw [getD_default_of_le (Nat.le_of_not_gt hi)] at hg
        exact absurd hg (by decide)
    split
    · exact KeepsDone.startWaitingMembers h hg
    · split
      · exact h
      · split
        · exact KeepsDone.rerunMembers h hti
        · split
          · exact KeepsDone.enterGroupAgain h hti
          · split
            · exact KeepsDone.returnGroup h hti
            · split
              · exact h
              · exact KeepsDone.passGroup h hti hr

theorem KeepsDone.releaseImplementation {a x : Stepping} {ti : Nat} {tells : Bool} (h : KeepsDone a x)
    (hti : ti < x.s.tasks.length) (hd : DoneBefore a.s ti (x.s.tasks.getD ti default)) :
    KeepsDone a (releaseImplementation x ti tells) := by
  ok_unfold [Workflow.releaseImplementation]
  repeat' kd_step
  all_goals first | exact hti | exact hd | assumption

private theorem KeepsDone.afterTake {a x : Stepping} {ti : Nat} {first : Int64} (h : KeepsDone a x) :
    KeepsDone a (afterTake x ti first) := by
  obtain ⟨hsh, hs, hh⟩ := memberTaskAfter_doneFields (x.s.tasks.getD ti default) (x.group.getD { place := 0 }) first
  exact KeepsDone.put h rfl rfl rfl (TaskOK.congr (h.task ti) hsh hs hh)

private theorem KeepsDone.releaseGroupImplementation {a x : Stepping} {ti : Nat} {tells : Bool}
    {inputWaiters : List AgentWaiter} (h : KeepsDone a x) (hti : ti < x.s.tasks.length)
    (hg : grouped (x.s.tasks.getD ti default) = true) (hr : (x.s.tasks.getD ti default).state = TaskRunning) :
    KeepsDone a (releaseGroupImplementation x ti tells inputWaiters) := by
  refine releaseGroupImplementation_inv (KeepsDone a) h hti hg (fun _ h => KeepsDone.settleGroup h) ?_
  intro b p hb he hp _
  let V := releaseMemberView b ti p
  let R := Workflow.releaseImplementation V ti tells
  let first := (x.s.tasks.getD ti default).«at»
  have hi : ti < b.s.tasks.length := by rw [he]; exact hti
  have hv : KeepsDone a V := KeepsDone.put hb rfl rfl rfl (TaskOK.congr (hb.task ti) rfl rfl rfl)
  have hV : V.s.tasks.getD ti default = memberView (b.s.tasks.getD ti default) p := releaseMemberView_task b hi
  have hd : DoneBefore a.s ti (V.s.tasks.getD ti default) := by
    intro hdone
    rw [hV, show (memberView (b.s.tasks.getD ti default) p).state = (b.s.tasks.getD ti default).state from rfl,
      he, hr] at hdone
    exact absurd hdone (by decide)
  have hr' : KeepsDone a R := KeepsDone.releaseImplementation hv
    (by simpa only [V, releaseMemberView, putTask, List.length_set] using hi) hd
  have hA : KeepsDone a (afterTake R ti first) := KeepsDone.afterTake hr'
  have hF := (releaseMember_frame b tells hi hp).2.1
  rw [afterMemberReport_eq, hF]
  simp only [Bool.false_eq_true, ↓reduceIte]
  apply kd_ite
  · apply KeepsDone.settleGroup
    exact KeepsDone.mk hA (forgetMember_tasks _ _ _) (by unfold forgetMember; split <;> rfl)
      (by unfold forgetMember; split <;> rfl)
  · exact hA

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
  | base row g h =>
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

/-- A reviewer's round: its approval or rejection writes evidence before any task is made done, then the move (of the
round's own task, the reference's) or the return keeps `KeepsDone` from there; a stuck round writes no task. -/
theorem settleRound_reached {s : State} {x : Stepping} {ti : Nat} {row : Row} {before : Round} {at' : Core.Time}
    {c : Handoff} {n : Notice} {w : StepRecord} (h : NoNew s x) (hti : ti < x.s.tasks.length) :
    Reached s (settleRound x ti row before at' c n w) := by
  have hx : KeepsDone x x := NoNew.toKeeps h
  unfold Workflow.settleRound
  dsimp only
  generalize hrr : reviewRound x.s (x.s.tasks.getD ti default) row at' = rr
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
    · rw [ite_eq_right c2]; exact ⟨_, hR, KeepsDone.returnWork hR.toKeeps hti'⟩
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

/-- A taken report's stepping before the settle: what rule 17 writes, then at most one move of its own task, the
reference's own task. -/
theorem reachAt_reached {s : State} {t : Core.Time} {r : Report} {st : Stepping}
    (hN : (s.tasks.map (·.id)).Nodup) (hti : Case.index s r < s.tasks.length) (h : C5Reach.ReachAt s t r st) :
    Reached s st := by
  induction h with
  | pre hp => exact (pre_noNew hN hp).reached
  | moveOn c n w hp _ =>
    have hP := pre_noNew hN hp
    exact ⟨_, hP, KeepsDone.moveOn hP.toKeeps (DoneBefore.self _ _)⟩
  | returnWork c reason n w hp _ =>
    have hP := pre_noNew hN hp
    exact ⟨_, hP, KeepsDone.returnWork hP.toKeeps (by rw [length_of_shape hP.2.2.1]; exact hti)⟩
  | settleRound row before at' c n w hp _ =>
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

theorem doneOut_refuse {s : State} {a X : Stepping} {status : Int64} {code w : String} (ha : NoNew s a)
    (h : KeepsDone a X) : DoneOut s (refuse X status code w) :=
  doneOut_keeps ha (KeepsDone.emit (f := { (default : Effect) with kind := EffectRefuse, refuse := { status, code, words := w } }) h)

theorem doneOut_refuseSpent {s : State} {a X : Stepping} {r : Report} {code w : String} (ha : NoNew s a)
    (h : KeepsDone a X) : DoneOut s (refuseSpent X r code w) :=
  doneOut_refuse ha (KeepsDone.spend h)

private theorem doneOut_reportOn (s : State) (t : Core.Time) (r : Report) (hN : (s.tasks.map (·.id)).Nodup) :
    DoneOut s (reportOn { s, effects := [], «at» := t } r).out := by
  have ha : NoNew s { s, effects := [], «at» := t } := NoNew.refl hN [] t
  have hk : KeepsDone { s, effects := [], «at» := t } { s, effects := [], «at» := t } := ha.toKeeps
  rcases report_cases s r with h | h | h | h | h | h | h | h | h | ⟨hJ, hRL⟩ | h
  · rw [reportOn_invalidReturnTo h]
    exact doneOut_refuse ha hk
  · rw [reportOn_noRun h]
    obtain ⟨code, w, h1⟩ :=
      servesNoRun_shape (s := s) (t := t) (T := s.tasks.getD (taskIndex s.tasks r.task).1 default) (r := r)
    rw [h1]
    exact doneOut_refuse ha hk
  · obtain ⟨w, hw⟩ := reportOn_stale (t := t) (g := none) h
    rw [hw]
    exact doneOut_refuseSpent ha hk
  · obtain ⟨code, w, hw⟩ := reportOn_noTask (t := t) (g := none) h
    rw [hw]
    exact doneOut_refuseSpent ha hk
  · obtain ⟨w, hw⟩ := reportOn_author (t := t) (g := none) h
    rw [hw]
    exact doneOut_refuse ha hk
  · obtain ⟨w, hw⟩ := reportOn_superseded (t := t) (g := none) h
    rw [hw]
    exact doneOut_refuse ha hk
  · obtain ⟨code, w, hw⟩ := reportOn_ahead (t := t) (g := none) h
    rw [hw]
    exact doneOut_refuse ha hk
  · obtain ⟨w, hw⟩ := reportOn_behind (t := t) (g := none) h
    rw [hw]
    exact doneOut_refuse ha (kd_ite (kd_ite (KeepsDone.emit hk) (KeepsDone.owe hk)) hk)
  · obtain ⟨w, hw⟩ := reportOn_stalePlace (t := t) (g := none) h
    rw [hw]
    exact doneOut_refuse ha hk
  · rcases reportOn_later (t := t) (g := none) hJ hRL with ⟨code, w, hw⟩ | ⟨status, code, w, hw⟩
    · rw [hw]
      exact doneOut_refuseSpent ha hk
    · rw [hw]
      exact doneOut_refuse ha hk
  · obtain ⟨st, hR, hout⟩ := C5Reach.reportOn_takenAt (t := t) h
    have hti : Case.index s r < s.tasks.length :=
      (taskIndex_found_proof (OfTask.bools h.1.1.1).2.1).1
    rw [hout]
    obtain ⟨a, ha, hk⟩ := reachAt_reached hN hti hR
    exact doneOut_of (ha.keeps (KeepsDone.settleAttestations hk))

theorem doneOut_report (s : State) (t : Core.Time) (r : Report) (hN : (s.tasks.map (·.id)).Nodup) :
    DoneOut s (report s t r) := by
  have hMember (ti : Nat) (m : Int64) :
      DoneOut s (afterMemberReport (reportOn (memberStart s t ti m) r) ti
        (s.tasks.getD ti default).«at» s.agentWaiters).out := by
    let X := reportOn (memberStart s t ti m) r
    let A := afterTake X ti (s.tasks.getD ti default).«at»
    obtain ⟨hf, hat⟩ := memberReport_afterTake s t r ti m
    have hsh : A.s.tasks.map shape = s.tasks.map shape := by
      have h := congrArg (List.map shape) hf
      simpa only [List.map_map, Function.comp_def, withoutMemberWrite, C5Reach.strip, shape] using h
    have ha : NoNew s A := ⟨hN, hat, hsh, fun j hd => Or.inl ((congrArg (·.state)
      (withoutMemberWrite_getD hf j)).symm.trans hd)⟩
    have hs : ∀ id p, KeepsDone A (settleGroup (forgetMember A id p) ti s.agentWaiters) := by
      intro id p
      have ht : (forgetMember A id p).s.tasks = A.s.tasks := forgetMember_tasks A id p
      exact KeepsDone.settleGroup (KeepsDone.mk ha.toKeeps ht (by unfold forgetMember; split <;> rfl)
        (by unfold forgetMember; split <;> rfl))
    change DoneOut s (afterMemberReport X ti (s.tasks.getD ti default).«at» s.agentWaiters).out
    rw [afterMemberReport_eq]
    split
    · exact doneOut_keeps ha (KeepsDone.settleAttestations (kd_ite (hs _ _) ha.toKeeps))
    · exact doneOut_keeps ha (kd_ite (hs _ _) ha.toKeeps)
  refine report_by_member (DoneOut s) (fun _ => doneOut_reportOn s t r hN) ?_ (fun ti m _ _ _ => hMember ti m)
  intro ti m hm h0 _
  unfold lateMember
  dsimp only
  rw [reportMember_place hm h0]
  split
  · exact doneOut_reportOn s t r hN
  · split
    · exact hMember ti m
    · exact doneOut_refuse (NoNew.refl hN [] t) (KeepsDone.refl _ hN)

/-- An own pull request's event moves at most the task it names, from the walk's reference itself (its tasks are the
input's), so the move is of a task no gate of the walk made done (`DoneBefore`). -/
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
    | (refine doneOut_keeps (a := { s := { s with pullRequest := p.pullRequest }, effects := [], «at» := t }) ha ?_
       first
         | (obtain ⟨hi, hg, hr⟩ := groupEvent_parts (show groupEvent s p = true from ‹_›)
            exact KeepsDone.releaseGroupImplementation ha.toKeeps hi hg hr)
         | skip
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
         repeat' kd_step
         all_goals assumption)

/-- An `AwaitAgent` changes nothing, owes its start at once (`enterReady`), holds it in a wait (`waitAgent`), or, at a
task in a group, hands it to the members the group has not started (`handGroup`): S2's four answers
(`AwaitAgentRepeat.awaitAgent_cases`), none of which makes a task done. -/
theorem doneOut_awaitAgent (s : State) (t : Core.Time) (start : Owe) (hN : (s.tasks.map (·.id)).Nodup) :
    DoneOut s (awaitAgent s t start) := by
  have hE : ∀ ti, taskIndex s.tasks start.task = (ti, true) →
      EnterOK { s, effects := [], «at» := t } (s.tasks.getD ti default) := fun ti hti => by
    have h := EnterOK.fresh_ref (E := []) (t := t) hN start.task
    rwa [hti] at h
  rcases AwaitAgentRepeat.awaitAgent_cases s t start with h | ⟨ti, stp, hT, -, -, -, h⟩ |
      ⟨ti, stp, since, hT, -, -, h⟩ | ⟨ti, stp, -, hg, h⟩ <;> rw [h]
  · exact doneOut_same hN []
  · exact doneOut_keeps (NoNew.refl hN [] t) (KeepsDone.clearOwedHandOffWait
      (KeepsDone.mk (KeepsDone.enterReady (KeepsDone.refl _ hN) (hE ti hT.1)) rfl rfl rfl))
  · exact doneOut_keeps (NoNew.refl hN [] t) (KeepsDone.waitAgent
      (KeepsDone.forgetRunningAgent (KeepsDone.mootOwed (KeepsDone.refl _ hN))) (hE ti hT.1))
  · exact doneOut_keeps (NoNew.refl hN [] t) (KeepsDone.handGroup (KeepsDone.refl _ hN) (isStepPlace_of_grouped hg))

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
  · simp only [h1, h2, h3, h4, h7, h8, h9, h6, Bool.false_eq_true, ↓reduceIte]
    exact doneOut_same hN []

/-! ## The statement -/

/-- Over every event, from every state with distinct task ids on a plan that attests: a task the step leaves done,
that does not merge and that the input does not hold done, holds a pass from every attester that reads it, in the
output's evidence, at its passed head in the output and read at a head of the attester's (`AttestedByAll`, the passes
the gate of the settle reads). So a revoked input (or any task) is done again only as the settle of the attestations
makes it done, once each attester of it attested it again at the head it passed at. -/
def DoneOnlyThroughAttestation (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), (s.tasks.map (·.id)).Nodup → s.attests = true →
    ∀ T ∈ (stepFn s e).1.tasks, T.state = TaskDone → merges T = false →
      (∀ U ∈ s.tasks, U.id = T.id → U.state ≠ TaskDone) → AttestedByAll (stepFn s e).1 T.id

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
    rw [attestedByAll_iff, ← hgi, taskOf_at hNx hi]
    exact h1

/-- The statement's case occurs: a settle makes done a passed task, which does not merge, whose attestation is
complete (`SettleAttest.completeCase`). -/
theorem done_only_through_attestation_coverage :
    (SettleAttest.completeCase.s.tasks.map (·.id)).Nodup ∧ SettleAttest.completeCase.s.attests = true ∧
    (SettleAttest.completeCase.s.tasks.getD 0 default).state = TaskPassed ∧
    ((step SettleAttest.completeCase.s (NewSettle 300)).1.tasks.getD 0 default).state = TaskDone ∧
    merges ((step SettleAttest.completeCase.s (NewSettle 300)).1.tasks.getD 0 default) = false := by
  decide +kernel

/-- info: 'Workflow.done_only_through_attestation' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms done_only_through_attestation
/--
info: 'Workflow.done_only_through_attestation_coverage' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms done_only_through_attestation_coverage

end Workflow
