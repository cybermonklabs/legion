import Cores.Workflow.ProofsBase
import Cores.Workflow.AttestRules
import Cores.Workflow.Rows.Inputs
set_option maxErrors 100000

/-!
# Work that merged to main is never sent back: what one step must keep

INFRA-3570's spec at v107, R7: "A done task returns when a step that attests it fails and names it (R24). A task whose
work is already on main does not return: it merged by itself (R12), or a person merged it outside Legion's merge. Where
each task that a failure names is such a task, Legion refuses the failure". R24: "A task whose work is already on main,
because it merged by itself (R12) or a person merged it outside Legion's merge, does not return (R7)", and "A merge into
another issue's branch is no merge of the task's work". R17: "The record of a step that attests names each task that it
attested and each task that it failed". R13: "The retro moves no work back", and "A forward merge of main after that
step moves no work back".

The copy reads "its work is already on main" as `onMain` (`Attest.lean`, LEGION's decisions of 2026-12-17 23:45Z and
2026-12-18 00:51Z): its own pull request merged, and not into another issue's branch (`onMainByOwnPullRequest`), or its
last passed head an ancestor of the head of the issue's base branch (`passedHeadOnMain`, the loader's ancestry read: a
person merged it outside Legion's merge). The guarantee pins what "sent back" changes of such a task, and no more, since
the spec lets a merged task go forward (its merge moves it to verifying, R7) and close:

- its place (`«at»`): no step returns it to an earlier place;
- its count of returns (`pass`): a return is what the copy counts there (`returnInput`, `returnWork`, `rejoinAttester`
  each raise it), and the spec counts the returns of each task (R7);
- its pass (`stepsPassed`: passed, verifying or done): a return of a passed task takes its pass (R24, "revokes the
  attestation of that step ... also on one that already passed or is done");
- its done state (`isDone`, and `TaskDone` itself);
- its id and its own pull request's merge (`pullState`, `pullMergedIntoIssueBase`): a step neither moves the task to
  another index nor forgets that its own pull request merged;
- the loader's ancestry fact (`passedHeadOnMain`), which the loader computes at the task's passed head (WF-OM1): true
  after the step only where it was true before at the same passed head, and falling only for a task the input does not
  hold passed. A task passed again at a new head holds work its old head did not, so the copy drops its fact there
  (`passAttested`, ProgressProof's control_flag_outlives_head, INFRA-6532), and the place, count, pass and done state
  are then kept only while its work stays on main (`onMain` of the output). A task's work leaves main only that way,
  and never comes back within a step, so the guarantee composes over a run.

One move is not a return (LEGION 2026-12-18 20:16Z, on main's engine, `workflow/attestation.go:672-677` at 3161ca6b,
and (20) of 16:54Z: a settle's rejoin is no return): the settle's rejoin of an attester (`rejoinAttester`), also where
its own work is on main: where its join went stale (20:16Z), and where it waits for its attestation and its work was
rejected or its join is stale (LEGION 2026-12-19 02:28:59Z, main's `workflow/attestation.go:719` at 6ad3bb3e). It runs
the task's attesting step again: back at its first attesting place, running, waiting for the join of its next attempt,
its count raised (`rejoinedTask`). A task that implements nothing holds no work of its own to send back: the rejoin
keeps its id, its own pull request's merge (`pullState`, `pullMergedIntoIssueBase`), the loader's fact
`passedHeadOnMain` and its passed head (`passedHead`).
`NoneSentBack` reads each task on main in a step's input as not sent back (`NotSentBack`), or, where it implements
nothing, as not sent back from its rejoin (`RejoinedNotBack`); a task on main that implements anything keeps its count,
place and pass as before.

`MergedFailureRefused` is R7's refusal: a current report the copy judges, whose failure names only tasks whose work is
on main (`failureNames`, the names rule 14c reads), is refused (`Refusal`): nothing changes but the effect allocator,
and the report's key where the refusal spends it.

`StepMergedNeverBack` holds both over every event, from every state whose tasks meet the rows' contract
(`Rows.Contract`: distinct ids, implementing steps at step places, lines shorter than `2 ^ 62` steps), the one input
contract the guarantee reads. `RunMergedNeverBack` is the guarantee from the start of every run of events to its end
(`RunNotBack`: not sent back, or, for a task that implements nothing, not sent back from its rejoins); a step keeps the
tasks' ids and lines, so the contract of the run's first state holds of every state after it. The copy's `step` meets
both (`MergedNeverBackStep.lean`).
-/

namespace Workflow.MergedNeverBack

open Workflow

/-- `T'`, a step's output of the input's task `T`, is not sent back: the same task and own pull request's merge; the
ancestry fact true only where `T` held it at the same passed head, and falling only for a task `T` does not hold
passed; and while its work is on main (`onMain T'`), no return counted, no earlier place, its pass and its done state
kept. Its own pull request's merge is kept, and a passed task keeps its fact, so that last condition binds only a task
on main by its ancestry fact alone that `T` does not hold passed and whose fact fell. -/
def NotSentBack (T T' : Task) : Prop :=
  T'.id = T.id ∧ T'.pullState = T.pullState ∧ T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase ∧
    (T'.passedHeadOnMain = true → T.passedHeadOnMain = true ∧ T'.passedHead = T.passedHead) ∧
    (T.passedHeadOnMain = true → T'.passedHeadOnMain = false → stepsPassed T = false) ∧
    (onMain T' = true → T'.pass = T.pass ∧ T.«at» ≤ T'.«at» ∧
      (stepsPassed T = true → stepsPassed T' = true) ∧ (isDone T = true → isDone T' = true) ∧
      (T.state = TaskDone → T'.state = TaskDone))

instance (T T' : Task) : Decidable (NotSentBack T T') := by unfold NotSentBack; infer_instance

/-- doc.go lines 654-656, the settle's rejoin of `T` (`rejoinAttester`): back at its first attesting place, running,
waiting for the join of its next attempt, its count raised; every other field kept, its id, its own pull request's
merge, `passedHeadOnMain` and `passedHead` among them. -/
def rejoinedTask (T : Task) : Task :=
  { T with «at» := firstAttesting T, state := TaskRunning, wait := WaitJoin, pass := T.pass + 1,
           joinAttempt := T.joinAttempt + 1 }

/-- `T'`, a step's output of the input's task `T` that implements nothing, is not sent back from `T`'s rejoin (LEGION
2026-12-18 20:16Z, and 2026-12-19 02:28:59Z for the rejoin of a task waiting for its attestation): the rejoin is the one
move back, and nothing sends it back from there. -/
def RejoinedNotBack (T T' : Task) : Prop :=
  implements T = false ∧ NotSentBack (rejoinedTask T) T'

instance (T T' : Task) : Decidable (RejoinedNotBack T T') := by unfold RejoinedNotBack; infer_instance

/-- No task whose work is on main in the input `s` (`onMain`) is sent back in the output `out`: it is not sent back,
or it implements nothing and is not sent back from its rejoin. -/
def NoneSentBack (s : State) (out : State × List Effect) : Prop :=
  ∀ j < s.tasks.length, onMain (s.tasks.getD j default) = true →
    NotSentBack (s.tasks.getD j default) (out.1.tasks.getD j default) ∨
      RejoinedNotBack (s.tasks.getD j default) (out.1.tasks.getD j default)

instance (s : State) (out : State × List Effect) : Decidable (NoneSentBack s out) := by
  unfold NoneSentBack; infer_instance

/-- The tasks a report's failure names (R24: "its report names each task that it attests and that failed"), as rule 14c
reads them (`AttestRules.Names`, the spec form of `attestationOf`'s `attestationReport`): at a step place of a plan that
attests, the tasks the report names failed, or its step's one input where it names none and fails; none elsewhere. -/
def failureNames (s : State) (r : Report) : List String :=
  if !s.attests || !isStepPlace (Case.task s r) (Case.task s r).«at» then []
  else AttestRules.Names (attestedInputs s (Case.task s r) (Case.task s r).«at») (Case.row s r) r

/-- A step that refused the report `r`: nothing changed but the effect allocator, and the report's key where the
refusal spends it, and its one effect is the refusal. -/
def Refusal (s : State) (r : Report) (out : State × List Effect) : Prop :=
  (out.1 = { s with lastEffect := s.lastEffect + 1 } ∨
    out.1 = { s with applied := putApplied s.applied { key := r.key, report := r.body },
                     lastEffect := s.lastEffect + 1 }) ∧
  ∃ f, out.2 = [f] ∧ f.kind = EffectRefuse

/-- R7's refusal: a current report the copy judges, which is not a late review (`Case.late`), whose failure names tasks
each with its work on main (`onMain`), is refused. A LATE report is outside it, by LEGION's decision of 2026-12-18
17:14Z: the cutover changes nothing main does, and main takes a late report, which keeps no evidence
(`workflow/attestation.go:43-45` at main 689380f4) where the refusal reads it (`:510-529`, `:182-188`). The guarantee
itself is untouched: a late report sends no merged work back either, because `revocable` is false for work on main
(`NoneSentBack`, the other half of `MergedNeverBack`). -/
def MergedFailureRefused (s : State) (e : Event) (out : State × List Effect) : Prop :=
  e.kind = EventReport → Workflow.Judged s e.report → Workflow.Current s e.report → Case.late s e.report = false →
    failureNames s e.report ≠ [] →
    (∀ id ∈ failureNames s e.report, onMain (taskOf s.tasks id).1 = true) → Refusal s e.report out

/-- The guarantee at one step. -/
def MergedNeverBack (s : State) (e : Event) (out : State × List Effect) : Prop :=
  NoneSentBack s out ∧ MergedFailureRefused s e out

/-- Over every event, from every state whose tasks meet the rows' contract. -/
def StepMergedNeverBack (f : State → Event → State × List Effect) : Prop :=
  ∀ s e, Rows.Contract s → MergedNeverBack s e (f s e)

/-- The state a run of events leaves under `f`. -/
def runOf (f : State → Event → State × List Effect) (s : State) (es : List Event) : State :=
  es.foldl (fun x e => (f x e).1) s

/-- `T` rejoined `k` times. -/
def rejoinedN : Nat → Task → Task
  | 0, T => T
  | k + 1, T => rejoinedTask (rejoinedN k T)

/-- Over a run: `T'` is not sent back from `T` rejoined `k` times, none where `T` implements anything. -/
def RunNotBack (T T' : Task) : Prop :=
  ∃ k, (k = 0 ∨ implements T = false) ∧ NotSentBack (rejoinedN k T) T'

/-- Over every run from a state whose tasks meet the rows' contract: no task merged at the start is sent back at the
end, as `NotSentBack` reads it, but by the rejoins of a task that implements nothing. -/
def RunMergedNeverBack (f : State → Event → State × List Effect) : Prop :=
  ∀ s es, Rows.Contract s → ∀ j < s.tasks.length, onMain (s.tasks.getD j default) = true →
    RunNotBack (s.tasks.getD j default) ((runOf f s es).tasks.getD j default)

/-- The loader's ancestry fact is about the passed head it was read at (WF-OM1): a task of `s'` holds it only where the
same task of `s`, the state the loader read, held it, at the same passed head. Of a run's states this says that the
head the loader computed the fact at is the task's current passed head (ProgressProof's control_flag_outlives_head,
INFRA-6532). -/
def FlagAtLoadedHead (s s' : State) : Prop :=
  ∀ j, (s'.tasks.getD j default).passedHeadOnMain = true →
    (s.tasks.getD j default).passedHeadOnMain = true ∧
      (s'.tasks.getD j default).passedHead = (s.tasks.getD j default).passedHead

namespace JoinedGroupOnMain

private def joinedMainTask : Task :=
  let line : List LineStep :=
    [{ (default : LineStep) with phase := Implementing, role := Implementer, implements := true },
     { (default : LineStep) with phase := Testing, role := Tester, claim := "test" },
     { (default : LineStep) with phase := Reviewing, role := Reviewer, together := true, claim := "review" },
     { (default : LineStep) with phase := Merging, role := Merger }]
  { (default : Task) with
    id := "a", «at» := 2, state := TaskRunning, pullState := PullRequestMerged
    pullHead := "h", groupTaken := [2, 3], groupReturnTo := 1, line := line }

private def mergedPull : PullRequest := { (default : PullRequest) with state := PullRequestMerged, head := "h" }

private def joinedMainInput (verdict : String) : State :=
  { (default : State) with
    issue := "EXAMPLE-1", tasks := [joinedMainTask], pullRequest := mergedPull
    rows :=
      [{ (default : Row) with task := "a", place := 2, role := Tester, completed := 1, commit := "h", verdict := verdict },
       { (default : Row) with
         task := "a", place := 3, role := Reviewer, completed := 1, commit := "h", verdict := VerdictPass }] }

private def joinedMainFact : Event :=
  NewPullRequest 200 { (default : PullRequestEvent) with task := "a", pullRequest := mergedPull, own := true }

theorem contract : Rows.Contract (joinedMainInput VerdictFail) := by
  unfold Rows.Contract Rows.ImplementsAtSteps
  decide +kernel

/-- A joined rejection read after the task merged tells the tester and sends no work back. -/
theorem failed_keeps :
    let s := joinedMainInput VerdictFail
    let out := step s joinedMainFact
    NoneSentBack s out ∧ out.1.tasks = s.tasks ∧
      out.2.any (fun f => f.kind == EffectRoleMessage && f.message.«to» == "test") = true := by
  decide +kernel

/-- Changing the rejection to a pass lets the group move forward. -/
theorem passing_moves :
    let s := joinedMainInput VerdictPass
    let out := step s joinedMainFact
    NoneSentBack s out ∧ 2 < (out.1.tasks.getD 0 default).«at» := by
  decide +kernel

end JoinedGroupOnMain

/-- info: 'Workflow.MergedNeverBack.JoinedGroupOnMain.contract' depends on axioms: [propext, Classical.choice,
  Quot.sound] -/
#guard_msgs in #print axioms JoinedGroupOnMain.contract
/-- info: 'Workflow.MergedNeverBack.JoinedGroupOnMain.failed_keeps' depends on axioms: [propext, Classical.choice,
  Quot.sound] -/
#guard_msgs in #print axioms JoinedGroupOnMain.failed_keeps
/-- info: 'Workflow.MergedNeverBack.JoinedGroupOnMain.passing_moves' depends on axioms: [propext, Classical.choice,
  Quot.sound] -/
#guard_msgs in #print axioms JoinedGroupOnMain.passing_moves

end Workflow.MergedNeverBack
