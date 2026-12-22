import Cores.Workflow.Round
import Cores.Workflow.Witnesses.Round

/-!
# A person's untimed review decides the round

INFRA-3570 spec v109, R27, "A review of an earlier run": "For a person's review, it is the time of the review against
the start of the run, with 10 seconds for the two clocks." A review with no submission time (`submitted` 0, which the
decoder makes on purpose: `TestDecodingCarriesTheReviewOrder`) has no time to read against the run's start, and the
engine counts it as of this run (`workflow/review.go` `earlierRound` at 3e5132c7 and on main:
`review.SubmittedAt.IsZero() || raised.IsZero() || !review.SubmittedAt.Before(raised.Add(-answerSkew))` answers not
earlier). The copy's guard `!rv.byApp && rv.submitted != 0 && entry.raisedAt != 0 && rv.submitted + answerSkew <
entry.raisedAt` reads the same. Legion's own review is decided by the entry its submission names and is unchanged.

- `untimed_person_decides`: on task `a` at its review, the reviewer's run raised at 50 000, a person's request for
  changes at `h2` with no submission time decides the round: the reviewer's row holds it.
- `timed_before_start_decides_nothing` (the control): the same review submitted at 100, more than 10 seconds before the
  run's start, is of an earlier run and decides nothing, as before.

`Faults/UntimedReviewEarlier.lean` plants the guard before it, which reads the untimed review as of an earlier run.
-/

namespace Workflow.Witnesses.UntimedReview

open Workflow Workflow.Round Workflow.Rows.Fixtures Workflow.Witnesses.Round

/-- Task `a` at its review, the reviewer's run of entry 1 raised at 50 000, the reviewer's row completed at `h2`. -/
def state : State :=
  { at_ 2 1 MergeStateClean with
    runs := [run "a" 1 Implementer 1, { run "a" 2 Reviewer 1 with raisedAt := 50000 }],
    rows := [{ reviewRow default with completed := 200 }] }

/-- A person's request for changes of `acme/app#7` at `h2`, with write access, submitted at `submitted`. -/
def personReview (submitted : Core.Time) : Review :=
  { (default : Review) with repo := "acme/app", number := 7, id := 21, state := DecisionChangesRequested, head := "h2",
                            author := "person", canWrite := true, submitted }

/-- The reviewer's row's decision after `stepFn` takes the review event of `rv`. -/
def decidedBy (stepFn : State → Event → State × List Effect) (rv : Review) : String :=
  ((stepFn state (reviewEvent rv MergeStateClean)).1.rows.find? (fun w => w.role == Reviewer)).elim ""
    (fun w => w.decision.state)

/-- The person's untimed request for changes decides the round: the reviewer's row holds it. -/
def UntimedPersonDecides (stepFn : State → Event → State × List Effect) : Prop :=
  decidedBy stepFn (personReview 0) = DecisionChangesRequested

theorem untimed_person_decides : UntimedPersonDecides step := by
  unfold UntimedPersonDecides
  decide +kernel

/-- The control: submitted at 100, more than 10 seconds before the run's start at 50 000, the same review is of an
earlier run and decides nothing. -/
theorem timed_before_start_decides_nothing :
    decidedBy step (personReview 100) = "" ∧
      EarlierRunReview state (reviewEvent (personReview 100) MergeStateClean) := by
  refine ⟨by decide +kernel, ?_⟩
  unfold EarlierRunReview
  decide +kernel

/--
info: 'Workflow.Witnesses.UntimedReview.untimed_person_decides' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms untimed_person_decides
/--
info: 'Workflow.Witnesses.UntimedReview.timed_before_start_decides_nothing' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms timed_before_start_decides_nothing

end Workflow.Witnesses.UntimedReview
