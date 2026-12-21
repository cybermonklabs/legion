import Cores.Workflow.Round
import Cores.Workflow.Witnesses.Round

/-!
# A person's review webhook is inert with or without a submission time

Task `a` is reviewing, with a current run raised at 50 000. Neither an untimed request for changes
nor one submitted more than ten seconds before the run started affects any state or effect.
The earlier-run classifier remains useful for the historical reducer, but workflow execution
does not reach that reducer.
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

/-- The historical plant's observation: the decision after taking the raw review event of `rv`. -/
def decidedBy (stepFn : State → Event → State × List Effect) (rv : Review) : String :=
  ((stepFn state (reviewEvent rv MergeStateClean)).1.rows.find? (fun w => w.role == Reviewer)).elim ""
    (fun w => w.decision.state)

/-- The untimed webhook cannot reach the workflow's state or effects. -/
def UntimedPersonDecides (stepFn : State → Event → State × List Effect) : Prop :=
  stepFn state (reviewEvent (personReview 0) MergeStateClean) = (state, [])

theorem untimed_person_decides : UntimedPersonDecides step := by
  unfold UntimedPersonDecides
  decide +kernel

/-- The earlier-run case is also inert in workflow execution. -/
theorem timed_before_start_decides_nothing :
    step state (reviewEvent (personReview 100) MergeStateClean) = (state, []) ∧
      EarlierRunReview state (reviewEvent (personReview 100) MergeStateClean) := by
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
