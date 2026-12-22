import Cores.Workflow.Proofs

/-!
# OnMainOutside: work a person merged to main outside its own pull request is sent back

LEGION's decisions of 2026-12-17 23:45Z and 2026-12-18 00:51Z (INFRA-3570), on R7's "a task whose work is already on
main does not return: it merged by itself (R12), or a person merged it outside Legion's merge": "on main" is one
per-task fact, `onMain`, which is the task's own pull request merged to main (`onMainByOwnPullRequest`) or its last
passed head an ancestor of the base branch's head (`passedHeadOnMain`, the loader's ancestry read). Every rule reads
it: `revocable`, `standsOnMain`, `onMainFailure`, `ownOnMainFailure`, the settle's rejoins and holds, the late review,
`returnsLacking` and `rejoinsUnread`. The merge's gate keeps `onMainByOwnPullRequest`, which says the task's own merge
is already made.

`ownPullOnly` is the copy at `origin/infra-6532/row7-row8-fix` 0c7a203b, whose only reading of "on main" was the own
pull request. SeveralMerges' trace (`local/10082-on-main-outside-trace.lean`) is the state: a one-merge plan where
input `a` is done, a person merged `a`'s branch to main outside `a`'s own pull request, which stays open, and `t`'s
tester fails naming `a`. Under `ownPullOnly`, `a` is revocable and the failure sends its work back; under the copy it
is on main, so the failure names only work on main and is refused (FAILED_INPUTS_ON_MAIN), recording nothing.

`controls` reads both answers at the same state, and the control with `passedHeadOnMain` false, where `a` returns.
-/

namespace Workflow.Faults.OnMainOutside

open Workflow

/-- The copy's reading of "on main" at 0c7a203b: the own pull request alone. -/
def onMainOwnPullOnly (t : Task) : Bool := onMainByOwnPullRequest t

/-- `revocable` as it read before the fact: an input is sent back unless its own pull request merged. -/
def revocableOwnPullOnly (t : Task) : Bool := stepsPassed t && !onMainOwnPullOnly t

/-- The rule: an input whose work is on main (`onMain`) is not sent back. -/
def NoReturnOnMain (rev : Task → Bool) : Prop := ∀ t, onMain t = true → rev t = false

/-- The copy keeps it. -/
theorem revocable_rule : NoReturnOnMain revocable := by
  intro t h
  unfold revocable
  rw [h]
  simp

/-! ## SeveralMerges' trace -/

def cTester : String := "LEG-7/tester"
def cImplA : String := "LEG-7/impl-a"
def cImplB : String := "LEG-7/impl-b"

def doneInput (id claim head : String) : Task :=
  { (default : Task) with
    id, line := [{ (default : LineStep) with phase := Implementing, role := Implementer, claim, implements := true }],
    «at» := 1, state := TaskDone, passedHead := head,
    joinedHead := head, joinedInputs := [{ key := "head:" ++ id, head := head }] }

/-- `a` done at `a1`, its own pull request #7 open; `onMain'` says whether a person merged its branch to main outside
that pull request. `c` done at `c1`; `t`, the one merging task, at its tester. -/
def before (onMain' : Bool) : State :=
  { (default : State) with
    issue := "LEG-7", tree := "LEG-1", generation := 3, owner := "LEG-1/architect", attests := true,
    pullRequest := { (default : PullRequest) with state := PullRequestOpen, head := "t1", number := 12, task := "t" },
    movedAt := 100,
    tasks := [
      { doneInput "a" cImplA "a1" with
        pullState := PullRequestOpen, pullHead := "a1", passedHeadOnMain := onMain' },
      doneInput "c" cImplB "c1",
      { (default : Task) with
        id := "t",
        line := [{ (default : LineStep) with
                   phase := Testing, role := Tester, claim := cTester, attests := true, type := TypeTesting },
                 { (default : LineStep) with phase := Merging, role := Merger, claim := "LEG-7/merger" }],
        «at» := 1, state := TaskRunning, needs := ["a", "c"], joinedHead := "t0",
        attestationTargets := some ["a", "c"],
        joinedInputs := [{ key := "a", head := "a0" }, { key := "c", head := "c0" }], joinAttempt := 1,
        pullState := PullRequestOpen, pullHead := "t1" }],
    runs := [
      { (default : Run) with task := "a", place := 1, role := Implementer, claim := cImplA, entry := 1, given := true },
      { (default : Run) with task := "c", place := 1, role := Implementer, claim := cImplB, entry := 1, given := true },
      { (default : Run) with task := "t", place := 1, role := Tester, claim := cTester, entry := 1, given := true }] }

/-- `t`'s tester fails at `t1`, naming `a`, its read holding `a` at `a1` and `c` at `c1`. -/
def failsA : Report :=
  { (default : Report) with
    key := "t-fail", claim := cTester, role := Tester, task := "t", generation := 3, serving := 3, entry := 1,
    commit := "t1", verdict := VerdictFail, summary := "tests fail", body := "{\"head\":\"t1\",\"verdict\":\"fail\"}",
    record := "rec-t", version := 1, session := "s-tester", failedTasks := ["a"],
    read := { task := "t", position := 1, entry := 1, attempt := 1, head := "t1",
              inputs := [{ key := "a", head := "a1" }, { key := "c", head := "c1" }] } }

def onMainCase : State := before true
def ownPullCase : State := before false

/-! ## The facts, the controls and the refutation -/

theorem facts :
    onMain (onMainCase.tasks.getD 0 default) = true ∧
    onMainByOwnPullRequest (onMainCase.tasks.getD 0 default) = false ∧
    revocableOwnPullOnly (onMainCase.tasks.getD 0 default) = true ∧
    onMain (ownPullCase.tasks.getD 0 default) = false := by
  decide +kernel

/-- The controls: at the same state the copy refuses the failure and records nothing, where the old reading sent `a`
back; with the fact false, the copy sends `a` back too. -/
theorem controls :
    ((step onMainCase (NewReport 200 failsA)).2.map (·.refuse.code)) = ["FAILED_INPUTS_ON_MAIN"] ∧
    (step onMainCase (NewReport 200 failsA)).1.tasks = onMainCase.tasks ∧
    ((step ownPullCase (NewReport 200 failsA)).2.map (·.kind)) = [EffectOweTask, EffectOpen, EffectEndStep] ∧
    ((step ownPullCase (NewReport 200 failsA)).1.tasks.getD 0 default).state = TaskRunning ∧
    ((step ownPullCase (NewReport 200 failsA)).1.tasks.getD 0 default).pass = 1 := by
  decide +kernel

/-- The old reading sends back work that is on main. -/
theorem refutes : ¬ NoReturnOnMain revocableOwnPullOnly := by
  intro h
  have := h (onMainCase.tasks.getD 0 default) facts.1
  rw [facts.2.2.1] at this
  exact Bool.noConfusion this

/-- info: 'Workflow.Faults.OnMainOutside.revocable_rule' depends on axioms: [propext] -/
#guard_msgs in #print axioms revocable_rule
/-- info: 'Workflow.Faults.OnMainOutside.facts' depends on axioms: [propext] -/
#guard_msgs in #print axioms facts
/-- info: 'Workflow.Faults.OnMainOutside.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.OnMainOutside.refutes' depends on axioms: [propext] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.OnMainOutside
