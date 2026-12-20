import Cores.Workflow.ProgressStalls

/-!
# A pull request event moves a task on another step's row (INFRA-6532, t-g1-rhb)

`pullRequestEvent` judges a task standing at an implementing step by the Implementer's row at
`rolePlace t Implementer` (`Step.lean:656`), and all three of its moves read that row: the move at the row's commit
(`Step.lean:677-684`), and `applyOnMain` for a pull request closed or merged at another head (`Step.lean:666-673`).
Where the task stands at an implementing step whose role is not the Implementer, that row is another step's. The task
then moves from its own step on that row, and at its last step its merge's gate holds it (`passAttested`,
`Attest.lean:943-948`), waiting for its attestation at a step whose own row no report completed: the state is in
`Progress.Close.WorkNotStanding`. Go reads the same row (`core/workflow/held.go:31`).

In each case `z`'s line is its implementer, a step of the type implementation by its `builder`, and its merge; `z`
stands at the builder's step, place 2, the builder's run open; the one row is its implementer's of place 1, completed
at `h2`; and the event meets the event's contract (`EventOK`) from a state that keeps `Inv`, where no task waits for its
attestation.

* `atCommit_reaches`: its own pull request open at `h2`, the row's commit: the move, the gate shut (no read of `z`'s head
  at `h2` stands).
* `closed_reaches`: closed, `z` on main by its passed head, another task `u` open, which shuts the gate: `applyOnMain`.
* `mergedElsewhere_reaches`: merged at `h3`: `applyOnMain`, the gate shut as in the first case.
* `ownRow_control`: where the builder's own row is completed at `h2` too, the same event makes the same move, and the
  result is outside `WorkNotStanding`.
-/

namespace Workflow.Witnesses.UnstoodPullRow

open Workflow Workflow.Progress

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def builderStep : LineStep := { (default : LineStep) with phase := Implementing, role := "builder", claim := "b" }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

def testStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t" }

/-- `z` stands at its builder's step, place 2, the read of its own head standing at `h1`, its own pull request open at
`h2`; `onMainFlag` is whether its passed head is on main. -/
def z0 (onMainFlag : Bool) : Task :=
  { (default : Task) with
    id := "z", line := [implStep, builderStep, mergeStep], «at» := 2, state := TaskRunning,
    passedHead := "h1", joinedHead := "h1", joinedInputs := [{ key := "head:z", head := "h1" }],
    pullState := PullRequestOpen, pullHead := "h2", readComparedKnown := true, passedHeadOnMain := onMainFlag }

/-- Another open task, not started, which keeps the merge's gate shut. -/
def u0 : Task := { (default : Task) with id := "u", line := [testStep], state := TaskRunning }

def implRun : Run :=
  { (default : Run) with task := "z", place := 1, role := Implementer, claim := "i", entry := 1, given := true,
                         phase := Implementing }

def builderRun : Run :=
  { (default : Run) with task := "z", place := 2, role := "builder", claim := "b", entry := 1, given := true,
                         phase := Implementing }

def builderOpen : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "z", place := 2, role := "builder", claim := "b", entry := 1 }

/-- The implementer's row of place 1, completed at `h2`. -/
def implRow : Row :=
  { (default : Row) with task := "z", place := 1, role := Implementer, claim := "i", commit := "h2", completed := 100 }

/-- The builder's own row of place 2, completed at `h2`. -/
def builderRow : Row :=
  { (default : Row) with task := "z", place := 2, role := "builder", claim := "b", commit := "h2", completed := 120 }

def pullOf (state head : String) : PullRequest := { (default : PullRequest) with state, head, task := "z" }

def stateOf (tasks : List Task) (pr : PullRequest) (rows : List Row) : State :=
  { (default : State) with
    attests := true, runningAgentsKnown := true, generation := 3, tasks, pullRequest := pr,
    runs := [implRun, builderRun], openRuns := [builderOpen], rows }

/-- `z`'s own pull request's event, in the state `pr`. -/
def eventOf (pr : PullRequest) : Event :=
  { kind := EventPullRequest, «at» := 250, report := default, effect := 0, point := default,
    pullRequest := { (default : PullRequestEvent) with own := true, task := "z", pullRequest := pr } }

def atCommit : State := stateOf [z0 false] (pullOf PullRequestOpen "h2") [implRow]

def closed : State := stateOf [z0 true, u0] (pullOf PullRequestClosed "h2") [implRow]

def mergedElsewhere : State := stateOf [z0 false] (pullOf PullRequestMerged "h3") [implRow]

def ownRow : State := stateOf [z0 false] (pullOf PullRequestOpen "h2") [implRow, builderRow]

/-- **The move at the row's commit.** -/
theorem atCommit_reaches :
    Inv atCommit ∧ (∀ t ∈ atCommit.tasks, t.wait ≠ WaitAttestation) ∧
      EventOK atCommit (eventOf (pullOf PullRequestOpen "h2")) ∧
      IdsPositive (step atCommit (eventOf (pullOf PullRequestOpen "h2"))).2 ∧
      ((step atCommit (eventOf (pullOf PullRequestOpen "h2"))).1.tasks.getD 0 default).«at» = 2 ∧
      ((step atCommit (eventOf (pullOf PullRequestOpen "h2"))).1.tasks.getD 0 default).wait = WaitAttestation ∧
      Close.WorkNotStanding (step atCommit (eventOf (pullOf PullRequestOpen "h2"))).1 :=
  ⟨by inv_dec (fun _ => 0), by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel⟩

/-- **`applyOnMain` of a closed pull request.** -/
theorem closed_reaches :
    Inv closed ∧ (∀ t ∈ closed.tasks, t.wait ≠ WaitAttestation) ∧
      EventOK closed (eventOf (pullOf PullRequestClosed "h2")) ∧
      IdsPositive (step closed (eventOf (pullOf PullRequestClosed "h2"))).2 ∧
      ((step closed (eventOf (pullOf PullRequestClosed "h2"))).1.tasks.getD 0 default).«at» = 2 ∧
      ((step closed (eventOf (pullOf PullRequestClosed "h2"))).1.tasks.getD 0 default).wait = WaitAttestation ∧
      Close.WorkNotStanding (step closed (eventOf (pullOf PullRequestClosed "h2"))).1 :=
  ⟨by inv_dec (fun _ => 0), by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel⟩

/-- **`applyOnMain` of a pull request merged at another head.** -/
theorem mergedElsewhere_reaches :
    Inv mergedElsewhere ∧ (∀ t ∈ mergedElsewhere.tasks, t.wait ≠ WaitAttestation) ∧
      EventOK mergedElsewhere (eventOf (pullOf PullRequestMerged "h3")) ∧
      IdsPositive (step mergedElsewhere (eventOf (pullOf PullRequestMerged "h3"))).2 ∧
      ((step mergedElsewhere (eventOf (pullOf PullRequestMerged "h3"))).1.tasks.getD 0 default).«at» = 2 ∧
      ((step mergedElsewhere (eventOf (pullOf PullRequestMerged "h3"))).1.tasks.getD 0 default).wait =
        WaitAttestation ∧
      Close.WorkNotStanding (step mergedElsewhere (eventOf (pullOf PullRequestMerged "h3"))).1 :=
  ⟨by inv_dec (fun _ => 0), by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel⟩

/-- **The control.** Where the builder's own row is completed at `h2` too, the same event makes the same move, and the
result is outside `WorkNotStanding`. -/
theorem ownRow_control :
    ((step ownRow (eventOf (pullOf PullRequestOpen "h2"))).1.tasks.getD 0 default).wait = WaitAttestation ∧
      ((step ownRow (eventOf (pullOf PullRequestOpen "h2"))).1.tasks.getD 0 default).«at» = 2 ∧
      ¬ Close.WorkNotStanding (step ownRow (eventOf (pullOf PullRequestOpen "h2"))).1 := by
  decide +kernel

/-- info: 'Workflow.Witnesses.UnstoodPullRow.atCommit_reaches' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms atCommit_reaches
/-- info: 'Workflow.Witnesses.UnstoodPullRow.closed_reaches' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms closed_reaches
/--
info: 'Workflow.Witnesses.UnstoodPullRow.mergedElsewhere_reaches' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms mergedElsewhere_reaches
/-- info: 'Workflow.Witnesses.UnstoodPullRow.ownRow_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ownRow_control

end Workflow.Witnesses.UnstoodPullRow
