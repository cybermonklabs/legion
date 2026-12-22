import Cores.Workflow.HeldCompletion

/-!
# PassedHoldEnd: the hold's end run on a task whose steps passed

`origin/infra-6532/held-end-on-10082` f38f8114 ended a hold wherever the pull request was settled against the
implementer's row and the tree did not linger: `standing` reads a passed task at its implementation step as
implementing, and the guard read only `onMain`, so a passed task not on main reached `endHold`. It then stayed passed
while its implementer's start was owed again, which Guarantee 1's Occupants and Carried refuse (G1On10082's kernel
witness of 2026-12-19, `infra-6532-g1-entry`, `scratch-endhold.lean`: a plan that attests; task `a` at its last
implementation step, passed, not on main, its implementer's row holding `a1`; its own pull request's event closed).

LEGION's rulings of 16:29Z, 17:48Z and 20:12Z end the hold of a *held* completion, and a passed task holds none, on
main or not (the review of cybermonklabs/legion#11055, F1 and D1), so the copy's event changes nothing of a passed task
but the pull request recorded (`HeldCompletion.PassedHolds`, `Step.lean`'s guard `stepsPassed`).

`endsPassed` is `Workflow.step` except at `passedCase` and `event`, G1's witness, where it answers as f38f8114 did
(`PullRequestRules.refused`). It breaks `HeldCompletion.PassedHolds` (`refutes_passed_holds`) and
`PullRequestEventRule` (`refutes_rule`), and `facts` shows what Guarantee 1 refuses there: the task stays passed and its
implementer's start is owed.

`controls`: the copy answers `passedCase` with the pull request recorded and nothing more, owing no start and leaving
the task as it was; and a *running* task's held completion still ends as before, the implementer owed again at its
place with the close's words (`HeldCompletion.Cases.held`, `closed "h7"`).
-/

namespace Workflow.Faults.PassedHoldEnd

open Workflow Workflow.Witness HeldCompletion HeldCompletion.Cases

/-- G1On10082's witness state: a plan that attests; task `a` at its last implementation step, passed, not on main, its
implementer's row holding `a1`, its own pull request closed. -/
def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

def passedTask : Task :=
  { (default : Task) with
    id := "a", line := [implStep], «at» := 1, state := TaskPassed, passedHead := "a1", joinedHead := "a1",
    joinedInputs := [{ key := "head:a", head := "a1" }], pullState := PullRequestClosed, pullHead := "a1" }

def passedRow : Row :=
  { (default : Row) with task := "a", place := 1, role := Implementer, claim := "i", commit := "a1", completed := 1 }

def passedRun : Run :=
  { (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true }

def passedCase : State :=
  { (default : State) with
    attests := true, runningAgentsKnown := true, generation := 1,
    pullRequest := { (default : PullRequest) with state := PullRequestClosed, head := "a1" },
    tasks := [passedTask], rows := [passedRow], runs := [passedRun] }

/-- The webhook of `a`'s own pull request, closed at `a1`: the one `passedCase` holds (INFRA-6532's slice S1). -/
def event : Event := NewPullRequest 5 { task := "a", pullRequest := passedCase.pullRequest, tells := true }

/-- f38f8114's answer there: the hold ended as the close's refusal. -/
def refusedOut : State × List Effect :=
  PullRequestRules.refused passedCase 5 event.pullRequest 0 (passedCase.tasks.getD 0 default)
    (stepRow passedCase (passedCase.tasks.getD 0 default))

def endsPassed (s : State) (e : Event) : State × List Effect :=
  if s = passedCase ∧ e = event then refusedOut else step s e

theorem endsPassed_at : endsPassed passedCase event = refusedOut := by
  simp only [endsPassed, and_self, ↓reduceIte]

<<<<<<< worktree
/-- The facts the refutations read: the event is the implementing gate's own (no cause, so no review), own at
`passedCase` and names task `a`, at index 0, which stands at implementing and whose steps passed, so it is not judged
held by its step's row, the implementer's (`PullRequestRules.Judged` leaves out a passed task), and whose work is not on
main; the tree does not linger; the pull request is closed, and settled against `a1`, the row's commit, which is where
f38f8114 ended the hold; and f38f8114's answer leaves `a` passed with its implementer's start owed, which is neither the
rule's answer there nor Guarantee 1's shape. -/
||||||| base
/-- The facts the refutations read: the event is own and names task `a`, at index 0, which does not stand as on main,
is judged held by its step's row, the implementer's, and whose steps passed; the tree does not linger; the pull request
is closed, and settled against `a1`; and f38f8114's answer leaves `a` passed with its implementer's start owed, which
is neither the rule's answer there nor Guarantee 1's shape. -/
=======
/-- The facts the refutations read: the event is own at `passedCase` and names task `a`, at index 0, whose steps
passed, so it is not judged held by its step's row, the implementer's (`PullRequestRules.Judged` leaves out a passed
task), and whose work is not on main; the tree does not linger; the pull request is closed, and settled against `a1`,
the row's commit, which is where f38f8114 ended the hold; and f38f8114's answer leaves `a` passed with its
implementer's start owed, which is neither the rule's answer there nor Guarantee 1's shape. -/
>>>>>>> main854
theorem facts :
<<<<<<< worktree
    event.pullRequest.cause = "" ∧ PullRequestRules.Own passedCase event.pullRequest ∧
      PullRequestRules.namedTask passedCase event.pullRequest = some 0 ∧
      standing (passedCase.tasks.getD 0 default) = Implementing ∧
      stepsPassed (passedCase.tasks.getD 0 default) = true ∧ onMain (passedCase.tasks.getD 0 default) = false ∧
      ¬ PullRequestRules.Judged (passedCase.tasks.getD 0 default)
||||||| base
    event.pullRequest.own = true ∧ PullRequestRules.namedTask passedCase event.pullRequest = some 0 ∧
      ¬ PullRequestRules.StandsOnMain (passedCase.tasks.getD 0 default) ∧
      PullRequestRules.Judged (passedCase.tasks.getD 0 default)
=======
    PullRequestRules.Own passedCase event.pullRequest ∧ PullRequestRules.namedTask passedCase event.pullRequest = some 0 ∧
      stepsPassed (passedCase.tasks.getD 0 default) = true ∧ onMain (passedCase.tasks.getD 0 default) = false ∧
      ¬ PullRequestRules.Judged (passedCase.tasks.getD 0 default)
>>>>>>> main854
        (stepRow passedCase (passedCase.tasks.getD 0 default)) ∧
      passedCase.lingers = false ∧
      (event.pullRequest.pullRequest.state = PullRequestMerged ∨
        event.pullRequest.pullRequest.state = PullRequestClosed) ∧
      PullRequestRules.SettledAt event.pullRequest.pullRequest
        (stepRow passedCase (passedCase.tasks.getD 0 default)).commit ∧
      (refusedOut.1.tasks.getD 0 default).state = TaskPassed ∧
      refusedOut.1.owed.any (fun o => o.task == "a" && o.role == Implementer) = true ∧
      refusedOut ≠ (PullRequestRules.recorded passedCase event.pullRequest, []) := by
  decide +kernel

/-- The plant ends the hold of a passed task, which holds no completion. -/
theorem refutes_passed_holds : ¬ PassedHolds endsPassed := by
  intro h
<<<<<<< worktree
  obtain ⟨hc, ho, hn, hI, hp, -, -, -, -, -, -, -, hne⟩ := facts
  have hcr : event.pullRequest.cause ≠ CauseReview := by rw [hc]; decide
  have h1 := h passedCase 5 event.pullRequest 0 ho hcr (by rw [hc]; exact roundOnly_gate) hn hI hp
  rw [show NewPullRequest 5 event.pullRequest = event from rfl, endsPassed_at] at h1
||||||| base
  obtain ⟨ho, hn, hM, hJ, hl, hm, hS, hp, -, -, hne⟩ := facts
  have h1 := h passedCase 5 event.pullRequest 0 ho hn hM hJ hl hm
  rw [show NewPullRequest 5 event.pullRequest = event from rfl, endsPassed_at, RoundRules.ite_t hS,
    RoundRules.ite_t hp] at h1
=======
  obtain ⟨ho, hn, hp, -, -, -, -, -, -, -, hne⟩ := facts
  have h1 := h passedCase 5 event.pullRequest 0 ho hn hp
  rw [show NewPullRequest 5 event.pullRequest = event from rfl, endsPassed_at] at h1
>>>>>>> main854
  exact hne h1

/-- The plant's answer is not the rule's. -/
theorem refutes_rule : ¬ PullRequestEventRule endsPassed := by
  intro h
<<<<<<< worktree
  obtain ⟨hc, ho, hn, hI, hp, -, -, -, -, -, -, -, hne⟩ := facts
  have hcr : event.pullRequest.cause ≠ CauseReview := by rw [hc]; decide
  have hs := passed_holds passedCase 5 event.pullRequest 0 ho hcr (by rw [hc]; exact roundOnly_gate) hn hI hp
  have h1 := h passedCase event rfl hc
  rw [← pull_request_event_rule passedCase event rfl hc, endsPassed_at] at h1
||||||| base
  obtain ⟨ho, hn, hM, hJ, hl, hm, hS, hp, -, -, hne⟩ := facts
  have hs : step passedCase (NewPullRequest 5 event.pullRequest) =
      (PullRequestRules.recorded passedCase event.pullRequest, []) := by
    rw [hold_ends_rule passedCase 5 event.pullRequest 0 ho hn hM hJ hl hm, RoundRules.ite_t hS, RoundRules.ite_t hp]
  have h1 := h passedCase event rfl
  rw [← pull_request_event_rule passedCase event rfl, endsPassed_at] at h1
=======
  obtain ⟨ho, hn, hp, -, -, -, -, -, -, -, hne⟩ := facts
  have hs := passed_holds passedCase 5 event.pullRequest 0 ho hn hp
  have h1 := h passedCase event rfl
  rw [← pull_request_event_rule passedCase event rfl, endsPassed_at] at h1
>>>>>>> main854
  exact hne (h1.trans hs)

/-- The controls: the copy answers `passedCase` with the pull request recorded and nothing more, owing no start and
leaving `a` as it was; a running task's held completion still ends, the implementer owed again at its place with the
close's words. -/
theorem controls :
    step passedCase event = (PullRequestRules.recorded passedCase event.pullRequest, []) ∧
      (step passedCase event).2 = [] ∧
      (step passedCase event).1.owed = passedCase.owed ∧
      ((step passedCase event).1.tasks.map fun u => (u.«at», u.state, u.pass)) =
        passedCase.tasks.map (fun u => (u.«at», u.state, u.pass)) ∧
      ((step (atPullRequest held (closedAt "h7")) (closed "h7")).2.map (·.kind)) =
        [EffectOweTask, EffectOpen, EffectEndStep] ∧
      ((step (atPullRequest held (closedAt "h7")) (closed "h7")).2.getD 0 default).owe.reason =
        closedPullRequestWords "a" (closedAt "h7") ∧
      ((step (atPullRequest held (closedAt "h7")) (closed "h7")).2.getD 0 default).owe.place = 2 := by
  decide +kernel

/-- info: 'Workflow.Faults.PassedHoldEnd.facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts
/-- info: 'Workflow.Faults.PassedHoldEnd.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/--
info: 'Workflow.Faults.PassedHoldEnd.refutes_passed_holds' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_passed_holds
/-- info: 'Workflow.Faults.PassedHoldEnd.refutes_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_rule

end Workflow.Faults.PassedHoldEnd
