import Cores.Workflow.Step

/-!
# What the functions of a group of joined steps keep

Each lemma below states, for any property `K` of steppings, that a function of `group.go`'s copy keeps `K` where each
write it makes keeps `K`. A guarantee about steppings (`KeepsPast`, `KeepsDone`, ...) then holds through a group's
entry, its settle and a member's report once it is shown for the writes themselves, the same way each guarantee is shown
for the functions of a task that stands in no group.
-/

namespace Workflow.GroupLoops

open Workflow

variable (K : Stepping → Prop)

theorem enterMembers_keeps {t : Task} {mb : Bool} {c : Handoff} {reason : String}
    (h : ∀ st p told, K st → K (enterMember st t p mb c reason told false default)) :
    ∀ (ps : List Int64) (st : Stepping) (told : Notice), K st → K (enterMembers st t mb c reason ps told)
  | [], _, _, hk => hk
  | p :: ps, st, told, hk => by
    simp only [enterMembers]
    exact enterMembers_keeps h ps _ default (h st p told hk)

/-- A group's entry keeps `K` where its write of the task and each member's entry do. -/
theorem enterGroup_keeps {st : Stepping} {t : Task} {mb : Bool} {c : Handoff} {reason : String} {ended : Notice}
    (hput : K { st with s.tasks := putTask st.s.tasks (taskIndex st.s.tasks t.id).1
      { t with groupTaken := [], groupReturnTo := 0 } })
    (h : ∀ st p told, K st →
      K (enterMember st { t with groupTaken := [], groupReturnTo := 0 } p mb c reason told false default)) :
    K (enterGroup st t mb c reason ended) := by
  unfold enterGroup
  exact enterMembers_keeps K h _ _ _ hput

theorem handMembers_keeps {ti : Nat} {start : Owe}
    (h : ∀ st p, K st →
      K (enterMember st (st.s.tasks.getD ti default) p start.movedBack start.report start.reason default true
        start.failed)) :
    ∀ (ps : List Int64) (st : Stepping), K st → K (handMembers ti start ps st)
  | [], _, hk => hk
  | p :: ps, st, hk => by
    simp only [handMembers]
    split
    · exact handMembers_keeps h ps st hk
    · exact handMembers_keeps h ps _ (h st p hk)

/-- A hand-off of a group's start keeps `K` where each member's entry does, and the carry it sets and clears does. -/
theorem handGroup_keeps {st : Stepping} {ti : Nat} {start : Owe}
    (hcarry : ∀ st c, K st → K { st with carry := c })
    (h : ∀ st p, K st →
      K (enterMember st (st.s.tasks.getD ti default) p start.movedBack start.report start.reason default true
        start.failed))
    (hk : K st) : K (handGroup st ti start) := by
  unfold handGroup
  exact hcarry _ _ (handMembers_keeps K h _ _ (hcarry _ _ hk))

theorem rerunEach_keeps {ti : Nat}
    (h : ∀ st (p : Int64) (reason : String), K st →
      K (enterMember st (st.s.tasks.getD ti default) p false default reason default false default)) :
    ∀ (ms : List (MemberReport × String)) (st : Stepping), K st → K (rerunEach st ti ms)
  | [], _, hk => hk
  | (m, reason) :: ms, st, hk => by
    simp only [rerunEach]
    exact rerunEach_keeps h ms _ (h st m.place reason hk)

/-- A rerun of a group's stale members keeps `K` where its write of the task and each member's entry do. -/
theorem rerunMembers_keeps {st : Stepping} {ti : Nat} {reports stale : List MemberReport} {head : String}
    (hput : ∀ rs c, K st →
      K { st with s.tasks := putTask st.s.tasks ti (rerunTask (st.s.tasks.getD ti default) rs c) })
    (h : ∀ st (p : Int64) (reason : String), K st →
      K (enterMember st (st.s.tasks.getD ti default) p false default reason default false default))
    (hk : K st) : K (rerunMembers st ti reports stale head) := by
  unfold rerunMembers
  exact rerunEach_keeps K h _ _ (hput _ _ hk)

theorem endGroupRunsLoop_keeps {t : Task} {carried : MemberReport} {target : Int64}
    (htell : ∀ st n, K st → K (tellEnded st n)) (hemit : ∀ st f, K st → K (emit st f).2) :
    ∀ (ms : List MemberReport) (acc : Stepping × Notice × StepRecord), K acc.1 →
      K (endGroupRunsLoop t carried target ms acc).1
  | [], _, hk => hk
  | m :: ms, (st, ended, worked), hk => by
    simp only [endGroupRunsLoop]
    have ht : K (if ms.isEmpty then st else tellEnded st (endingOf st.s (memberView t m.place) m.step.phase m.row
        m.entry).1) := by
      split
      · exact hk
      · exact htell _ _ hk
    split
    · exact endGroupRunsLoop_keeps htell hemit ms _ ht
    · exact endGroupRunsLoop_keeps htell hemit ms _ (hemit _ _ ht)

theorem endGroupRuns_keeps {st : Stepping} {t : Task} {reports : List MemberReport} {carried : MemberReport}
    {target : Int64} (htell : ∀ st n, K st → K (tellEnded st n)) (hemit : ∀ st f, K st → K (emit st f).2)
    (hk : K st) : K (endGroupRuns st t reports carried target).1 :=
  endGroupRunsLoop_keeps K htell hemit reports (st, default, default) hk

theorem returnMembersAttested_keeps {ti : Nat}
    (h : ∀ st p c, K st → K (returnAttestedAt st ti p c).2) :
    ∀ (ms : List MemberReport) (acc : Stepping × Bool), K acc.1 → K (returnMembersAttested ti ms acc).1
  | [], _, hk => hk
  | m :: ms, (st, held), hk => by
    simp only [returnMembersAttested]
    split
    · exact returnMembersAttested_keeps h ms _ (h st m.place _ hk)
    · exact returnMembersAttested_keeps h ms _ hk

theorem endMembersHeld_keeps {t : Task} (hemit : ∀ st f, K st → K (emit st f).2) :
    ∀ (ms : List MemberReport) (st : Stepping), K st → K (endMembersHeld t ms st)
  | [], _, hk => hk
  | m :: ms, st, hk => by
    simp only [endMembersHeld]
    exact endMembersHeld_keeps hemit ms _ (hemit _ _ hk)

/-- The gate of a group's return keeps `K` where each failed member's return of inputs, its write of the task and each
run's end do. -/
theorem returnGroupAttested_keeps {st : Stepping} {ti : Nat} {reports : List MemberReport}
    (hret : ∀ st p c, K st → K (returnAttestedAt st ti p c).2)
    (hput : ∀ st, K st → K { st with s.tasks := putTask st.s.tasks ti
      { st.s.tasks.getD ti default with groupTaken := [], groupReturnTo := 0 } })
    (hemit : ∀ st f, K st → K (emit st f).2) (hk : K st) : K (returnGroupAttested st ti reports).2 := by
  unfold returnGroupAttested
  split
  · exact hk
  · dsimp only
    split
    · exact hk
    · exact endMembersHeld_keeps K hemit _ _ (hput _ (returnMembersAttested_keeps K hret _ _ hk))

/-- A group's return keeps `K` where its gate, its runs' ends, its write of the task, the carry and the return of the
task do. -/
theorem returnGroup_keeps {st : Stepping} {ti : Nat} {reports : List MemberReport}
    (hret : ∀ st p c, K st → K (returnAttestedAt st ti p c).2)
    (hputT : ∀ st, K st → K { st with s.tasks := putTask st.s.tasks ti
      { st.s.tasks.getD ti default with groupTaken := [], groupReturnTo := 0 } })
    (hput : ∀ st' (t : Task), K st' → t = st.s.tasks.getD ti default →
      K { st' with s.tasks := putTask st'.s.tasks ti { t with groupTaken := [], groupReturnTo := 0 } })
    (hemit : ∀ st f, K st → K (emit st f).2) (htell : ∀ st n, K st → K (tellEnded st n))
    (hcarry : ∀ st c, K st → K { st with carry := c })
    (hwork : ∀ st rt c reason n w, K st → K (returnWork st ti rt c reason n w)) (hk : K st) :
    K (returnGroup st ti reports) := by
  unfold returnGroup
  dsimp only
  by_cases hh : (returnGroupAttested st ti reports).1 = true
  · rw [if_pos hh]
    exact returnGroupAttested_keeps K hret hputT hemit hk
  · rw [if_neg hh]
    exact hcarry _ _ (hwork _ _ _ _ _ _ (hcarry _ _ (hput _ _ (endGroupRuns_keeps K htell hemit hk) rfl)))

/-- A group's pass keeps `K` where its runs' ends, its write of the task, the carry and the move do. -/
theorem passGroup_keeps {st : Stepping} {ti : Nat} {reports : List MemberReport}
    (hput : ∀ st' (t : Task), K st' → t = st.s.tasks.getD ti default →
      K { st' with s.tasks := putTask st'.s.tasks ti
        { t with groupTaken := [], groupReturnTo := 0, «at» := (reports.getLastD default).place } })
    (hemit : ∀ st f, K st → K (emit st f).2) (htell : ∀ st n, K st → K (tellEnded st n))
    (hcarry : ∀ st c, K st → K { st with carry := c })
    (hmove : ∀ st c n w, K st → K (moveOn st ti c n w)) (hk : K st) :
    K (passGroup st ti reports) := by
  unfold passGroup
  exact hcarry _ _ (hmove _ _ _ _ (hcarry _ _ (hput _ _ (endGroupRuns_keeps K htell hemit hk) rfl)))

/-- A loop over `l` from `init` keeps `K` where each turn keeps it, whether it goes on or stops. -/
theorem forIn_keeps {α : Type} (l : List α) (f : α → Stepping → Id (ForInStep Stepping))
    (h : ∀ a st, K st → K (ForInStep.value (Id.run (f a st)))) :
    ∀ (init : Stepping), K init → K (Id.run (forIn l init f))
  := by
  induction l with
  | nil => intro init hk; exact hk
  | cons a l ih =>
    intro init hk
    simp only [List.forIn_cons]
    have h1 := h a init hk
    generalize hfa : f a init = x at h1
    cases x with
    | done y => exact h1
    | yield y => exact ih y h1

/-- The loop of `startWaitingMembers`: each waiting member whose agent is free starts (`enterReady`). -/
theorem startWaitingMembers_keeps {st : Stepping} {ti : Nat}
    (h : ∀ st (p : Int64) (step : LineStep) (claim : String) (c : Handoff), K st →
      K (enterReady st (memberView (st.s.tasks.getD ti default) p) step claim false c "" default false default))
    (hk : K st) : K (startWaitingMembers st ti) := by
  unfold startWaitingMembers
  dsimp only [Id.run, pure, bind]
  split
  · exact hk
  · refine forIn_keeps K _ _ (fun p y hy => ?_) _ hk
    dsimp only [Id.run, pure, bind]
    split
    · exact hy
    · split
      · exact hy
      · exact h _ _ _ _ _ hy
