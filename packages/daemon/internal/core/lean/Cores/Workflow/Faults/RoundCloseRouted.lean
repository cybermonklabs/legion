import Cores.Workflow.Witnesses.Round

/-!
# RoundCloseRouted: the reviewer's report closes the answered round nowhere in the core's effects

The planted fault of `report` before c2101c3a: the reviewer's completion cleared the task's round episode
(`clearRound`) and emitted no close of it; the composed route closed it `answered` after the step from the episode the
step cleared (`core/daemon`'s `answerRound`). Since c2101c3a the core closes the episode it cleared itself, as the
report's last effect, after any open of the next round (Go `core/workflow/step.go:236`, `:280` and `:293-299` at
c2101c3a; `TestStepRoundObligationReopensBeforeClosing`). The old copy is the copy's `report` with every close of kind
`round` taken out of its effects: the rest of its output was the same.

Task `a` of `Witnesses/Round.lean` at its review (2), holding round episode 1, effect 1 the last emitted; its reviewer
completes at `h2` with no decision, so the round answers nothing and opens again.

- `ClosesAnsweredLast`: the step's last effect is the `answered` close of episode 1, and an open of the next round's
  obligation comes before it.
- `fires`: the old `report` closes nothing. `refutes`: it breaks `ClosesAnsweredLast`.
- `control`: the copy meets it; `control_here`: a reviewer's report of a task that held no episode closes nothing.
-/

namespace Workflow.Faults.RoundCloseRouted

open Workflow Workflow.Witnesses.Round
open Workflow.Rows.Fixtures (reportOf)

/-- The copy's `report` before c2101c3a: its effects hold no close of kind `round`. -/
def reportOld (s : State) («at» : Core.Time) (r : Report) : State × List Effect :=
  let out := report s «at» r
  (out.1, out.2.filter fun f => !(f.kind == EffectClose && f.close.kind == ObligationRound))

/-- Task `a` at its review holding round episode 1, effect 1 the last emitted. -/
def roundOpen1 : State :=
  { at_ 2 1 MergeStateClean with tasks := [{ (at_ 2 1 MergeStateClean).tasks.getD 0 default with round := 1 }],
                                 lastEffect := 1 }

/-- The reviewer's report of entry 1 at `h2`, with no decision. -/
def reviewerDone : Report :=
  { reportOf "reviewer-1" Reviewer "a" 1 "" "reviewed" with body := "{}", record := "rec", version := 1, session := "s" }

/-- The `answered` close of episode 1. -/
def answered1 : Core.Close :=
  { kind := ObligationRound, subject := "LEG-7/a/reviewer/round", episode := 1, outcome := Core.Answered }

/-- c2101c3a: the reviewer's report closes the episode it cleared last, after the open of the next round. -/
def ClosesAnsweredLast (rep : State → Core.Time → Report → State × List Effect) : Prop :=
  ((rep roundOpen1 200 reviewerDone).2.getLast?.map fun f => (f.kind, f.close)) = some (EffectClose, answered1) ∧
    (rep roundOpen1 200 reviewerDone).2.dropLast.any (fun f => f.kind == EffectOpen && f.open.kind == ObligationRound)
      = true

/-- The fault fires: the old `report` emits no close of episode 1. -/
theorem fires :
    ¬ (reportOld roundOpen1 200 reviewerDone).2.any (fun f => f.kind == EffectClose) ∧
      ((reportOld roundOpen1 200 reviewerDone).2.getLast?.map fun f => (f.kind, f.close)) ≠
        some (EffectClose, answered1) := by
  decide +kernel

/-- CLOSED: `ClosesAnsweredLast` refuses the old `report`. -/
theorem refutes : ¬ ClosesAnsweredLast reportOld := fun h => fires.2 h.1

/-- The control: the copy meets `ClosesAnsweredLast`. -/
theorem control : ClosesAnsweredLast report := by
  unfold ClosesAnsweredLast
  decide +kernel

/-- The control: a reviewer's report of a task that held no episode closes nothing. -/
theorem control_here :
    ¬ (report (at_ 2 1 MergeStateClean) 200 reviewerDone).2.any (fun f => f.kind == EffectClose) := by
  decide +kernel

/-- info: 'Workflow.Faults.RoundCloseRouted.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.RoundCloseRouted.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RoundCloseRouted.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.RoundCloseRouted.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.RoundCloseRouted
