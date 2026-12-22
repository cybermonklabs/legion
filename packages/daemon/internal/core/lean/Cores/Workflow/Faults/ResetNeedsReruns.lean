import Cores.Workflow.Witnesses.Round

/-!
# ResetNeedsReruns: a head change at the merge with no approval stales nothing unless a rerun is already owed

The planted fault of `resetOn`'s branch for an approval that already reads no, before c2101c3a (at 896d456b
`testing && len(t.Reruns) > 0 && standing(t) == Merging`): a head change without a forward merge of main at the merge
made the steps it names stale only where a rerun was already owed, so a task at its merge that never had a saved
approval (a pre-upgrade task) kept its stale passes over the new head. Since c2101c3a the change makes them stale at
the merge whatever is owed, keeping the reason the approval last reset or else naming this one (Go
`core/workflow/approval.go:307-314` at c2101c3a).

Task `a` of `Witnesses/Round.lean` at its merge (3), the approval of its own pull request `acme/app#7` reading no and
never reset, no rerun owed; its pull request moves from `h2` to `h3` without a merge of main.

- `NonForwardAtMergeReruns`: the reviewer's step (2) is owed again in place.
- `fires`: the old `resetOn` leaves the task with no rerun. `refutes`: it breaks `NonForwardAtMergeReruns`.
- `control`: the copy meets it; `control_here`: the copy names why and holds the merger.
-/

namespace Workflow.Faults.ResetNeedsReruns

open Workflow Workflow.Witnesses.Round

/-- The copy's `resetOn` before c2101c3a. -/
def resetOnOld (st : Stepping) (ti : Nat) (x : OwnEvent) : Stepping :=
  match resetBy x with
  | some (why, testing) =>
    let stale := stalePlaces st.s (st.s.tasks.getD ti default) testing
    if st.s.pullRequest.approval.yes then
      let reset := { st with s.pullRequest.approval := { yes := false, head := "" }, s.pullRequest.resetWhy := why }
      if standing (st.s.tasks.getD ti default) == Merging then rerunAgain reset ti why stale testing else reset
    else
      let t := st.s.tasks.getD ti default
      if testing && !t.reruns.isEmpty && standing t == Merging then
        rerunAgain st ti st.s.pullRequest.resetWhy stale true
      else st
  | none => st

/-- Task `a` at its merge with no saved approval. -/
def legacyAtMerge : Stepping := stepping (atMerge (approval false))

/-- The move of `acme/app#7` from `h2` to `h3` without a merge of main. -/
def nonForward : OwnEvent := .change (pull "h2" MergeStateClean) (pull "h3" MergeStateClean) true

/-- c2101c3a: at the merge such a change owes the reviewer's step again, whatever was owed. -/
def NonForwardAtMergeReruns (ro : Stepping → Nat → OwnEvent → Stepping) : Prop :=
  (ro legacyAtMerge 0 nonForward).s.tasks.map (·.reruns) = [[2]]

/-- The fault fires: the old `resetOn` owes nothing. -/
theorem fires :
    (resetOnOld legacyAtMerge 0 nonForward).s.tasks.map (·.reruns) ≠ [[2]] ∧
      (resetOnOld legacyAtMerge 0 nonForward).s.tasks.map (·.reruns) = [[]] := by
  decide +kernel

/-- CLOSED: `NonForwardAtMergeReruns` refuses the old `resetOn`. -/
theorem refutes : ¬ NonForwardAtMergeReruns resetOnOld := fun h => fires.1 h

/-- The control: the copy meets `NonForwardAtMergeReruns`. -/
theorem control : NonForwardAtMergeReruns resetOn := by
  unfold NonForwardAtMergeReruns
  decide +kernel

/-- The reset names why. Its caller sends the hold (`core/workflow/approval.go:300–311`). -/
theorem control_here :
    let reset := resetOn legacyAtMerge 0 nonForward
    reset.s.pullRequest.resetWhy = "the head changed without a forward merge of main" ∧
      reset.s.pullRequest.mergerTold = "" ∧
      (tellMerger reset 0).s.pullRequest.mergerTold = "hold@h2" := by
  decide +kernel

/-- info: 'Workflow.Faults.ResetNeedsReruns.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.ResetNeedsReruns.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ResetNeedsReruns.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.ResetNeedsReruns.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.ResetNeedsReruns
