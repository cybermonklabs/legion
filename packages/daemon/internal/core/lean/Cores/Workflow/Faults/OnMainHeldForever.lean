import Cores.Workflow.HeldCompletion

/-!
# OnMainHeldForever: the hold's end as a refusal guarded off a task on main, and nothing in its place

CutoverCopy found that `endHold` (d9287261) refuses and enters again a held task whose own pull request a person merged
to main at another head than the held commit, raising its count of returns, so `MergedNeverBack` cannot hold. One
answer guards `endHold` with `!onMain` and does nothing else: the completion stays held, and since a merged pull
request changes no more, nothing ends the hold. LEGION ruled at 2026-12-18 20:12Z that such a hold ends by applying the
task's step as work on main, its passed head the merged head (`PullRequestRules.onMainApplied`).

`guarded` is `Workflow.step` except at `HeldCompletion.Cases.onMainHeld`, task `a` held at `h2` and on main by its own
pull request merged at `h7`, and #42's merge to main at `h7`, where it answers as the guarded copy would: the pull
request recorded, the completion still held (`guardedOut`). It breaks `HeldCompletion.HoldEndsRule`
(`refutes_ends`) and `PullRequestEventRule` (`refutes_rule`).

`controls` shows each instrument fires for the reason the plant is wrong and stays quiet where it should: the copy moves
`a` on to place 3 with its passed head `h7` while the plant leaves it at place 2; at the merged head `h2` itself the
plant is the copy, which moves `a` on (LEGION 15:40Z).
-/

namespace Workflow.Faults.OnMainHeldForever

open Workflow Workflow.Witness HeldCompletion HeldCompletion.Cases

/-- #42's merge to main at `h7`. -/
def event : Event := merged "h7" false

/-- The guarded copy's answer at `onMainHeld` and `event`: the pull request recorded, the completion still held. -/
def guardedOut : State × List Effect := (PullRequestRules.recorded onMainHeld event.pullRequest, [])

def guarded (s : State) (e : Event) : State × List Effect :=
  if s = onMainHeld ∧ e = event then guardedOut else step s e

theorem guarded_at : guarded onMainHeld event = guardedOut := by
  simp only [guarded, and_self, ↓reduceIte]

/-- The facts the refutations read: the event is own and names task `a`, at index 0, which does not stand as on main
and is held at `h2`; the tree does not linger; the pull request merged at `h7`, settled against `h2`; `a`'s work is on
main; the plant's answer is not the end as work on main. -/
theorem facts :
    event.pullRequest.own = true ∧ PullRequestRules.namedTask onMainHeld event.pullRequest = some 0 ∧
      ¬ PullRequestRules.StandsOnMain (onMainHeld.tasks.getD 0 default) ∧
      PullRequestRules.Judged (onMainHeld.tasks.getD 0 default)
        (stepRow onMainHeld (onMainHeld.tasks.getD 0 default)) ∧
      onMainHeld.lingers = false ∧
      (event.pullRequest.pullRequest.state = PullRequestMerged ∨
        event.pullRequest.pullRequest.state = PullRequestClosed) ∧
      PullRequestRules.SettledAt event.pullRequest.pullRequest
        (stepRow onMainHeld (onMainHeld.tasks.getD 0 default)).commit ∧
      PullRequestRules.WorkOnMain (onMainHeld.tasks.getD 0 default) event.pullRequest ∧
      stepsPassed (onMainHeld.tasks.getD 0 default) = false ∧
      guardedOut ≠ PullRequestRules.onMainApplied onMainHeld 300 event.pullRequest 0 (onMainHeld.tasks.getD 0 default)
        (stepRow onMainHeld (onMainHeld.tasks.getD 0 default)) := by
  decide +kernel

private theorem namesNoGroup : PullRequestRules.NamesNoGroup onMainHeld event.pullRequest := by
  intro i hi
  have he : i = 0 := Option.some.inj (hi.symm.trans (show PullRequestRules.namedTask onMainHeld event.pullRequest = some 0 from rfl))
  subst i
  decide +kernel

/-- The guarded plant does not end the hold. -/
theorem refutes_ends : ¬ HoldEndsRule guarded := by
  intro h
  obtain ⟨ho, hn, hM, hJ, hl, hm, hS, hW, hp, hne⟩ := facts
  have hnp : ¬ (stepsPassed (onMainHeld.tasks.getD 0 default) = true) := by rw [hp]; decide
  have hrun : ¬ ((onMainHeld.tasks.getD 0 default).state ≠ TaskRunning) := by decide +kernel
  have h1 := h onMainHeld 300 event.pullRequest 0 namesNoGroup ho hn hM hJ hl hm
  rw [show NewPullRequest 300 event.pullRequest = event from rfl, guarded_at, RoundRules.ite_f hrun,
    RoundRules.ite_t hS, RoundRules.ite_f hnp, RoundRules.ite_t hW] at h1
  exact hne h1

/-- The guarded plant's answer is not the rule's. -/
theorem refutes_rule : ¬ PullRequestEventRule guarded := by
  intro h
  obtain ⟨ho, hn, hM, hJ, hl, hm, hS, hW, hp, hne⟩ := facts
  have hnp : ¬ (stepsPassed (onMainHeld.tasks.getD 0 default) = true) := by rw [hp]; decide
  have hrun : ¬ ((onMainHeld.tasks.getD 0 default).state ≠ TaskRunning) := by decide +kernel
  have hs : step onMainHeld (NewPullRequest 300 event.pullRequest) =
      PullRequestRules.onMainApplied onMainHeld 300 event.pullRequest 0 (onMainHeld.tasks.getD 0 default)
        (stepRow onMainHeld (onMainHeld.tasks.getD 0 default)) := by
    rw [hold_ends_rule onMainHeld 300 event.pullRequest 0 namesNoGroup ho hn hM hJ hl hm, RoundRules.ite_f hrun,
      RoundRules.ite_t hS, RoundRules.ite_f hnp, RoundRules.ite_t hW]
  have h1 := h onMainHeld event rfl namesNoGroup
  rw [← pull_request_event_rule onMainHeld event rfl namesNoGroup, guarded_at] at h1
  exact hne (h1.trans hs)

/-- The controls: at `onMainHeld` and `event` the copy moves `a` on to place 3 with its passed head `h7`, and the plant
leaves `a` at place 2; at the merged head `h2` the plant is the copy, which moves `a` on. -/
theorem controls :
    (step onMainHeld event).1.tasks.map (fun u => (u.«at», u.passedHead)) = [(3, "h7")] ∧
      (guarded onMainHeld event).1.tasks.map (·.«at») = [2] ∧
      guarded onMainHeld (merged "h2" false) = step onMainHeld (merged "h2" false) ∧
      (step onMainHeld (merged "h2" false)).1.tasks.map (·.«at») = [3] := by
  decide +kernel

/-- info: 'Workflow.Faults.OnMainHeldForever.facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts
/-- info: 'Workflow.Faults.OnMainHeldForever.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.OnMainHeldForever.refutes_ends' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_ends
/-- info: 'Workflow.Faults.OnMainHeldForever.refutes_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_rule

end Workflow.Faults.OnMainHeldForever
