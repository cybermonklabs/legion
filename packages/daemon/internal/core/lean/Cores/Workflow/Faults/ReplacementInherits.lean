import Cores.Workflow.Witnesses.Round

/-!
# ReplacementInherits: a replacement pull request at the merge inherits the approval it never had

The planted fault of `pullRequestStep` before S3's Go 08819779 (f1, deep review finding 3 of #11469; 9bea3468 and
e2f01752; Go `pullRequestStep`, `core/workflow/approval.go:752-772`, and `resetForReplacement`, `:317-350` at 08819779;
`TestAReplacementPullRequestAtTheMergeIsAResetOfItsOwn`, `approval_replacement_test.go`): an event of a task whose merge
stood on its pull request `#7` and whose own pull request is now `#8`, opened on its branch after `#7` closed unmerged,
went straight to the gate or the round. `#8` holds no approval and no reason, so the merger's legacy exemption
(`tellMerger`) told nothing and nothing owed a review: the task waited at its merge for ever. Since 08819779 each pull
request event of the task first applies `resetForReplacement` (`replacedAtMerge`): the replacement is a reset of its own,
its approval reads no told why (`replacedWhy`), its review round is owed (and, at another head than `#7`'s last one, what
a new commit owes), the merger is told to hold, and the merge is bound to `#8`.

Task `a` implements (1), tests (2), is reviewed (3) and merges (4); it stands at its merge bound to `acme/app#7`, whose
row last stood at `h3`; its own pull request is `acme/app#8`, open at `h3`, and the state holds `#8`. A push event of
`#8` comes.

- `ReplacementResets`: after the event the approval's reason is `replacedWhy`'s, the reviewer's step (3) is owed again,
  and the merge is bound to `#8`.
- `fires`: the old `pullRequestStep` leaves the reason empty, nothing owed and the merge on `#7`. `refutes`: it breaks
  `ReplacementResets`.
- `control`: the copy meets it. `control_here`: the copy owes the reviewer's start told that reason and tells the merger
  to hold; at another head than `#7`'s last one it owes the tester's step too; the controls of the Go test change
  nothing: the merge bound to `#8` already, bound to none, or a state that holds `#7`, not the replacement.
-/

namespace Workflow.Faults.ReplacementInherits

open Workflow
open Workflow.Rows.Fixtures (implementer tester task run issue)
open Workflow.Witnesses.Round (reviewer merger pull)

/-- The copy's `pullRequestStep` before 08819779: the gate's or the round's event alone. -/
def pullRequestStepOld (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect :=
  if p.cause == "" then pullRequestEvent s «at» p else roundEvent s «at» p

/-- Implement (1), test (2), review (3), merge (4). -/
def line : List LineStep := [implementer, tester, reviewer, merger]

/-- `acme/app#number`, open at `head`. -/
def pullOf (number : Int64) (head : String) : PullRequest := { pull head MergeStateClean with number, base := "main" }

/-- Task `a` at its merge bound to `bound`, whose row last stood at `boundHead`, its own pull request `acme/app#8` open
at `h3`; the state holds `held`. -/
def replaced (bound : Int64) (boundHead : String) (held : PullRequest) : State :=
  { issue [{ task "a" line 4 with pullState := PullRequestOpen, pullHead := "h3", pullRepo := "acme/app", pullNumber := 8,
                                  mergePull := bound, mergePullHead := boundHead }]
      [run "a" 1 Implementer 1, run "a" 2 Tester 1, run "a" 3 Reviewer 1] with
    pullRequest := held }

/-- The replacement at `#7`'s last head, the state holding `#8`. -/
def atSameHead : State := replaced 7 "h3" (pullOf 8 "h3")

/-- A push event of `pr`, task `a`'s. -/
def push (pr : PullRequest) : PullRequestEvent := { task := "a", pullRequest := pr, tells := false, cause := "a push" }

/-- `replacedWhy`'s words for task `a`. -/
def why : String := "pull request acme/app#8 replaced pull request acme/app#7 and holds no approval of its own"

/-- What `ReplacementResets` reads of an answer: the approval's reason, the task's reruns and its merge binding. -/
def read (out : State × List Effect) : String × List (List Int64) × List Int64 :=
  (out.1.pullRequest.resetWhy, out.1.tasks.map (·.reruns), out.1.tasks.map (·.mergePull))

/-- 08819779: a replacement at the merge is a reset of its own. -/
def ReplacementResets (ps : State → Core.Time → PullRequestEvent → State × List Effect) : Prop :=
  read (ps atSameHead 300 (push (pullOf 8 "h3"))) = (why, [[3]], [8])

/-- The fault fires: the old `pullRequestStep` leaves the reason empty, nothing owed and the merge on `#7`. -/
theorem fires : read (pullRequestStepOld atSameHead 300 (push (pullOf 8 "h3"))) = ("", [[]], [7]) := by
  decide +kernel

/-- CLOSED: `ReplacementResets` refuses the old `pullRequestStep`. -/
theorem refutes : ¬ ReplacementResets pullRequestStepOld := fun h => absurd (h.symm.trans fires) (by decide +kernel)

/-- The control: the copy meets `ReplacementResets`. -/
theorem control : ReplacementResets pullRequestStep := by
  unfold ReplacementResets
  decide +kernel

/-- The control on the rest of the Go test: the copy owes the reviewer's start told why, the approval reading no, and
tells the merger to hold; at another head (`h2`) it owes what a new commit owes; bound to `#8` already, bound to none, or
with `#7` (closed) held, it changes nothing. -/
theorem control_here :
    ((pullRequestStep atSameHead 300 (push (pullOf 8 "h3"))).2.any fun f =>
      f.kind == EffectOweTask && f.owe.place == 3 && f.owe.reason == rerunWords (task "a" line 4) why) = true ∧
      (pullRequestStep atSameHead 300 (push (pullOf 8 "h3"))).1.pullRequest.approval.yes = false ∧
      (pullRequestStep atSameHead 300 (push (pullOf 8 "h3"))).1.pullRequest.mergerTold = "hold@h3" ∧
      read (pullRequestStep (replaced 7 "h2" (pullOf 8 "h3")) 300 (push (pullOf 8 "h3"))) = (why, [[2, 3]], [8]) ∧
      read (pullRequestStep (replaced 8 "h3" (pullOf 8 "h3")) 300 (push (pullOf 8 "h3"))) = ("", [[]], [8]) ∧
      read (pullRequestStep (replaced 0 "" (pullOf 8 "h3")) 300 (push (pullOf 8 "h3"))) = ("", [[]], [0]) ∧
      read (pullRequestStep (replaced 7 "h3" { pullOf 7 "h3" with state := PullRequestClosed }) 300
        (push { pullOf 7 "h3" with state := PullRequestClosed })) = ("", [[]], [7]) := by
  decide +kernel

/-- info: 'Workflow.Faults.ReplacementInherits.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.ReplacementInherits.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ReplacementInherits.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.ReplacementInherits.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.ReplacementInherits
