import Cores.Workflow.Step

/-!
# Several merges (LEGION's rules of 2026-12-17 23:11Z and decisions of 23:45Z, INFRA-3570's R7, R12, R13, R22)

A plan may hold several tasks that merge (`merges`: a task whose block says `merges`, or a top-level task no task
needs, `plan.Merging`). Each merging task goes to its own merge on its own pull request; a merge ends its task, not the
issue; the issue goes to verifying only when each merging task has merged. A task that needs a task that merges by
itself starts when that merge is on main, and a task that attests that input when the input passed its last step.

The statements, each over every step of the copy (`step`) or every stepping of the function that holds the rule:

- `take_merge_own`: each `take_merge` a step emits takes the merge of a merging task of its input that had not merged,
  from that task's own pull request, merged to main, by that pull request's repository and number; no step takes two
  merges of one task. With `MergedOnMain`, a merged task never merges again: each merging task merges at most once.
- `verifying_merged`: no step leaves the issue verifying (a task verifying) while a merging task has not merged.
- `take_verifies_iff`: the take of a merge leaves its task verifying, the issue's move into verifying, exactly where
  every other merging task has merged, and done otherwise.
- `starts_only_ready` and `start_pass_starts`: a task that waits for its inputs starts only where each need is ready
  (`needReady`: a need that merges by itself and that the task does not attest once its work is on main), and the
  settle's start pass starts each such task (it does not wait for ever).
- `merged_never_back` (MergedGate's `revoke_skips_merged`, restated): a task whose work is on main is never returned.

The input's contracts the statements name, which the runner's load keeps:

- `MergedOnMain`: a task that merges and has merged (done or verifying) has its work on main.
- `OwnMergeOnMain`: a task whose own pull request merged to main has its work on main (a merge commit holds the
  merged head; a squash merge would not).
- `PullLoaded`: at a pull request event of a task's own pull request, the task's own pull request as the state holds it
  is the event's (the loader reads the task's row, which the event's fact wrote).
-/

namespace Workflow.SeveralMerges

/-! ## The contracts -/

def Distinct (s : State) : Prop := (s.tasks.map (·.id)).Nodup

def MergedOnMain (s : State) : Prop :=
  ∀ t ∈ s.tasks, merges t = true → isDone t = true → onMain t = true

def OwnMergeOnMain (s : State) : Prop :=
  ∀ t ∈ s.tasks, onMainByOwnPullRequest t = true → onMain t = true

def PullLoaded (s : State) (e : Event) : Prop :=
  e.kind = EventPullRequest → e.pullRequest.own = true →
    ∀ t ∈ s.tasks, t.id = e.pullRequest.task →
      t.pullState = e.pullRequest.pullRequest.state ∧ t.pullHead = e.pullRequest.pullRequest.head ∧
      t.pullMergeForward = e.pullRequest.pullRequest.mergeForward ∧
      t.pullMergedIntoIssueBase = e.pullRequest.pullRequest.mergedIntoIssueBase ∧
      t.pullRepo = e.pullRequest.pullRequest.repo ∧ t.pullNumber = e.pullRequest.pullRequest.number

/-- The contracts together. -/
def Loaded (s : State) (e : Event) : Prop :=
  Distinct s ∧ MergedOnMain s ∧ OwnMergeOnMain s ∧ PullLoaded s e

/-! ## The statements -/

/-- The pull request `f` takes is `T`'s own, merged to main. -/
def TakesOwn (f : Effect) (T : Task) : Prop :=
  onMainByOwnPullRequest T = true ∧ f.merge = { repo := T.pullRepo, number := T.pullNumber }

/-- The issue is verifying: a task stands verifying, which only the take of the issue's last merge leaves. -/
def IssueVerifying (s : State) : Prop := ∃ t ∈ s.tasks, t.state = TaskVerifying

/-- Every merging task has merged. -/
def AllMerged (s : State) : Prop := ∀ t ∈ s.tasks, merges t = true → isDone t = true

/-- No merge ended the issue while a merging task had not merged. -/
def VerifyingMerged (s : State) : Prop := IssueVerifying s → AllMerged s

end Workflow.SeveralMerges
