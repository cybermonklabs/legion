import Cores.Workflow.Faults.MergeFinishStalls
import Cores.Workflow.Faults.MergeFinishRead

/-!
# MergeFinishOldSplit: a merge finished by 7a(2)'s earlier case split, which read the open links alone

7a(2)'s earlier form split "its work is on main" for a task with no pull request of its own on `linked`, the open
links the review reads (`Engine.LinkedPullRequests`), and read no hold of the close: (ii) each pull request in `linked`
merged to main, (iii) `linked` empty (`OldWorkOnMain`). Its link contract quantified over `linked` alone
(`OldLinkContract`), so it held of every state with `linked` empty. The loader leaves every link but an open one out of
`linked`, so two link sets were misread:

- one link merged onto the base (`mergedOnly`: `linked` empty, `linkedMerged` set). The old form reads it as case
  (iii), "the issue links none"; it is case (ii). `merged_only_cases`: the old contract and the old case (iii) hold
  and the old case (ii) does not; the new contract holds of the set `[mergedOnBase]`, the copy finishes `m`'s merge,
  and `m` meets the new case (ii) and not the new case (iii).
- one unread link (`linkHeld`: `Stalls.mergeOwed` with `closeHeld` set, `linked` empty). The old case (iii) holds of
  a task made verifying there, so a finish that drops the hold meets the old statement. `unread_only_cases`: the old
  contract and the old form hold of `m` as the plant leaves it; the new contract holds of the set `[unread]`, and `m`
  meets none of the new three cases.

The plant `finishesUnread` is the copy, except at `linkHeld` and the merger's report `e1`, where it finishes `m`'s merge
as the old case split allows: the copy's answer as if no link held the close, with `closeHeld` as the loader gave it.
7a(2) refutes it (`unread_fires`, `unread_refuted`). The controls: the copy at the same input takes the report and
leaves `m` running at its merge (`copy_holds`), and the copy meets 7a(2) over every event (`control`).

The earlier form read no branch either. `Faults/MergeFinishRead.lean`'s plant, the copy before the branch read,
finishes `m`'s merge though no read of its branch found it clear; the earlier form holds of its output, by case (iii),
and 7a(2), whose cases (ii) and (iii) need the branch read clear as the merge's finish does, refutes it
(`branch_unread_fires`, `branch_unread_refuted`).
-/

namespace Workflow.Faults.MergeFinishOldSplit

open Workflow DoneKept Progress.Stalls Workflow.Faults.MergeFinishStalls

/-! ## 7a(2)'s earlier forms -/

/-- The earlier case (ii): no pull request of its own, no link ended without merging as the issue's, and each pull
request in `linked` merged to main. -/
def OldAllMerged (s : State) (T : Task) : Prop :=
  (∀ U ∈ s.tasks, U.id = T.id → U.pullState = "") ∧ s.linkedClosed = false ∧ s.linked ≠ [] ∧
    ∀ p ∈ s.linked, mergedToMain p = true

instance (s : State) (T : Task) : Decidable (OldAllMerged s T) := by unfold OldAllMerged; infer_instance

/-- The earlier case (iii): no pull request of its own, no link ended without merging as the issue's, and `linked`
empty. -/
def OldNoneLinked (s : State) (T : Task) : Prop :=
  (∀ U ∈ s.tasks, U.id = T.id → U.pullState = "") ∧ s.linkedClosed = false ∧ s.linked = []

instance (s : State) (T : Task) : Decidable (OldNoneLinked s T) := by unfold OldNoneLinked; infer_instance

/-- The earlier `WorkOnMain`. -/
def OldWorkOnMain (s : State) (T : Task) : Prop := onMain T = true ∨ OldAllMerged s T ∨ OldNoneLinked s T

instance (s : State) (T : Task) : Decidable (OldWorkOnMain s T) := by unfold OldWorkOnMain; infer_instance

/-- The earlier `LinkContract`, over `linked` alone. -/
def OldLinkContract (s : State) : Prop :=
  (∀ p ∈ s.linked, p.state = PullRequestOpen ∨ p.state = PullRequestMerged ∨ p.state = PullRequestClosed) ∧
    (∀ p ∈ s.linked, p.state = PullRequestOpen → s.closeHeld = true) ∧
    ∀ p ∈ s.linked, p.state = PullRequestClosed ∨ p.state = PullRequestMerged ∧ p.mergedIntoIssueBase = true →
      s.linkedClosed = true

instance (s : State) : Decidable (OldLinkContract s) := by unfold OldLinkContract; infer_instance

/-! ## A set whose one link merged onto the base -/

/-- `Stalls.mergeOwed` as the loader gives it where the issue's one link merged onto the base: a merged link is no
open link, so `linked` is empty, and it sets `linkedMerged`. -/
def mergedOnly : State := { mergeOwed with linkedMerged := true }

/-- **A merged-only set**: the copy finishes `m`'s merge at its merger's report. The earlier form reads the set as case
(iii), "the issue links none", and not as case (ii); the new form reads it as case (ii), every link merged onto the
base, and not as case (iii). -/
theorem merged_only_cases :
    ((step mergedOnly e1).1.tasks.getD 0 default).state = TaskVerifying ∧
      OldLinkContract mergedOnly ∧ OldNoneLinked mergedOnly ((step mergedOnly e1).1.tasks.getD 0 default) ∧
      ¬ OldAllMerged mergedOnly ((step mergedOnly e1).1.tasks.getD 0 default) ∧
      LinkContract mergedOnly [.mergedOnBase] ∧
      AllLinksMerged mergedOnly [.mergedOnBase] ((step mergedOnly e1).1.tasks.getD 0 default) ∧
      ¬ NothingLinked mergedOnly [.mergedOnBase] ((step mergedOnly e1).1.tasks.getD 0 default) := by
  decide +kernel

/-! ## A set whose one link is unread: the plant -/

/-- The plant's answer at `linkHeld`: the copy's finish as if no link held the close, `closeHeld` as the loader gave
it. -/
def unreadOut : State × List Effect :=
  let o := step { linkHeld with closeHeld := false } e1
  ({ o.1 with closeHeld := true }, o.2)

/-- The plant: the copy, except that the merger's report at `linkHeld` finishes `m`'s merge, as the earlier case split
allows: `m` has no pull request of its own, no link ended without merging, and `linked` is empty. -/
def finishesUnread (s : State) (e : Event) : State × List Effect :=
  if s = linkHeld ∧ e = e1 then unreadOut else step s e

theorem unread_at : finishesUnread linkHeld e1 = unreadOut := by
  simp only [finishesUnread, and_self, ↓reduceIte]

/-- **An unread-only set**: the plant leaves `m` verifying though an unread link holds the close. The earlier contract
and the earlier form hold of it, by case (iii); the new contract holds of the set `[unread]`, and `m` meets neither
case (iii) nor any other case of the new form. -/
theorem unread_only_cases :
    (unreadOut.1.tasks.getD 0 default).state = TaskVerifying ∧ linkHeld.closeHeld = true ∧
      OldLinkContract linkHeld ∧ OldNoneLinked linkHeld (unreadOut.1.tasks.getD 0 default) ∧
      OldWorkOnMain linkHeld (unreadOut.1.tasks.getD 0 default) ∧
      LinkContract linkHeld [.unread] ∧ ¬ NothingLinked linkHeld [.unread] (unreadOut.1.tasks.getD 0 default) ∧
      ¬ WorkOnMain linkHeld [.unread] (unreadOut.1.tasks.getD 0 default) := by
  decide +kernel

/-- The plant fires: `m` merges, runs in the input and is verifying in the output, while its work meets none of the
three cases: an unread link holds the close. -/
theorem unread_fires :
    Rows.Contract linkHeld ∧ MergeContract linkHeld ∧ LinkContract linkHeld [.unread] ∧
      (unreadOut.1.tasks.getD 0 default) ∈ unreadOut.1.tasks ∧
      merges (unreadOut.1.tasks.getD 0 default) = true ∧ isDone (unreadOut.1.tasks.getD 0 default) = true ∧
      (∀ U ∈ linkHeld.tasks, U.id = (unreadOut.1.tasks.getD 0 default).id → isDone U = false) ∧
      ¬ WorkOnMain linkHeld [.unread] (unreadOut.1.tasks.getD 0 default) := by
  refine ⟨by unfold Rows.Contract Rows.ImplementsAtSteps; decide +kernel, ?_⟩
  decide +kernel

/-- **7a(2) refutes the plant.** -/
theorem unread_refuted : ¬ MergingDoneOnMain finishesUnread := by
  intro h
  obtain ⟨hc, hm, hL, hmem, hg, hd, hU, hoff⟩ := unread_fires
  exact hoff (h linkHeld e1 [.unread] hc hm hL _ (by rw [unread_at]; exact hmem) hg hd hU)

/-- **Control**: the copy at the same input takes the merger's report and leaves `m` running at its merge. -/
theorem copy_holds :
    ((step linkHeld e1).1.tasks.getD 0 default).state = TaskRunning ∧
      (rowAt (step linkHeld e1).1.rows "m" 1 Merger).completed = 200 := by
  decide +kernel

/-- **Control**: the copy meets 7a(2) over every event. -/
theorem control : MergingDoneOnMain step := merging_done_on_main

/-! ## A branch with no clear read -/

/-- `Faults/MergeFinishRead.lean`'s plant at its merger's report on `MergeFinishRead.unread`, `Stalls.mergeOwed` with
`m`'s branch not read clear. -/
def branchOut : State × List Effect := MergeFinishRead.stepBefore MergeFinishRead.unread e1

/-- The plant fires: `m` merges, runs in the input and is verifying in the output, with no pull request of its own,
no link, and no clear read of its branch. The earlier form holds of it, by case (iii); the new form does not. -/
theorem branch_unread_fires :
    Rows.Contract MergeFinishRead.unread ∧ MergeContract MergeFinishRead.unread ∧
      LinkContract MergeFinishRead.unread [] ∧ (branchOut.1.tasks.getD 0 default) ∈ branchOut.1.tasks ∧
      merges (branchOut.1.tasks.getD 0 default) = true ∧ isDone (branchOut.1.tasks.getD 0 default) = true ∧
      (∀ U ∈ MergeFinishRead.unread.tasks, U.id = (branchOut.1.tasks.getD 0 default).id → isDone U = false) ∧
      OldLinkContract MergeFinishRead.unread ∧ OldWorkOnMain MergeFinishRead.unread (branchOut.1.tasks.getD 0 default) ∧
      ¬ WorkOnMain MergeFinishRead.unread [] (branchOut.1.tasks.getD 0 default) := by
  refine ⟨by unfold Rows.Contract Rows.ImplementsAtSteps; decide +kernel, ?_⟩
  decide +kernel

/-- **7a(2) refutes the plant that finishes on a branch with no clear read.** -/
theorem branch_unread_refuted : ¬ MergingDoneOnMain MergeFinishRead.stepBefore := by
  intro h
  obtain ⟨hc, hm, hL, hmem, hg, hd, hU, -, -, hoff⟩ := branch_unread_fires
  exact hoff (h MergeFinishRead.unread e1 [] hc hm hL _ hmem hg hd hU)

/--
info: 'Workflow.Faults.MergeFinishOldSplit.merged_only_cases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms merged_only_cases
/--
info: 'Workflow.Faults.MergeFinishOldSplit.unread_only_cases' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms unread_only_cases
/-- info: 'Workflow.Faults.MergeFinishOldSplit.unread_fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unread_fires
/--
info: 'Workflow.Faults.MergeFinishOldSplit.unread_refuted' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms unread_refuted
/-- info: 'Workflow.Faults.MergeFinishOldSplit.copy_holds' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_holds
/-- info: 'Workflow.Faults.MergeFinishOldSplit.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/--
info: 'Workflow.Faults.MergeFinishOldSplit.branch_unread_fires' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms branch_unread_fires
/--
info: 'Workflow.Faults.MergeFinishOldSplit.branch_unread_refuted' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms branch_unread_refuted

end Workflow.Faults.MergeFinishOldSplit
