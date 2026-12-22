import Cores.Workflow.HeldCompletion

/-!
# HeldForever: a held completion that its pull request's merge at another head, or its close, leaves held

The copy at `origin/infra-6532/held-completion` 13d96646 changed nothing but the pull request at an own pull request
event that merged the pull request at another head than a held completion's commit, or closed it without merging:
the completion stayed held, and since such a pull request changes no more (a reopen is a new pull request), no later
event moved its task. LEGION ruled at 2026-12-18 16:29Z and 17:48Z that the merge and the close end the hold as the
refusal the completion would have had, and that the implementer's start is owed again.

`foreverAt e` is `Workflow.step` except at `heldAt e`, `HeldCompletion.Cases.held` (the completion held at `h2` with no
pull request known yet) as the loader reads it at `e`, its pull request the event's (INFRA-6532's slice S1: so `e` is
the task's own), and the event `e`, where it answers as 13d96646's `step` did: the pull request recorded, nothing more. Two
plants: `mergedForever` at #42's merge at `h7` into another issue's branch, and `closedForever` at its close without
merging at `h7`. Each breaks `HeldCompletion.HoldEndsRule` (`refutes_ends_*`), `PullRequestEventRule`
(`refutes_rule_*`) and `HeldCompletion.NextMoveAfterEnd` (`refutes_next_move_*`): its answer is no refusal, owes nothing
and holds no start, so task `a` has no next move.

`controls` shows each instrument fires for the reason the plants are wrong and stays quiet where it should: the copy's
answer at each event owes the implementer at place 2 with the refusal's words and leaves `a` a next move, while each
plant's leaves none; at the merged head `h2` a plant is the copy, which moves `a` on.
-/

namespace Workflow.Faults.HeldForever

open Workflow Workflow.Witness HeldCompletion HeldCompletion.Cases

/-- `held` as the loader reads it at the event `e`: State.PullRequest is `e`'s pull request (`atPullRequest`). -/
def heldAt (e : Event) : State := atPullRequest held e.pullRequest.pullRequest

/-- 13d96646's answer at `heldAt e` and the event `e`: the pull request recorded, the completion still held. -/
def foreverOut (e : Event) : State × List Effect := (PullRequestRules.recorded (heldAt e) e.pullRequest, [])

/-- The plant at the event `e`. -/
def foreverAt (e : Event) (s : State) (e' : Event) : State × List Effect :=
  if s = heldAt e ∧ e' = e then foreverOut e else step s e'

/-- #42's merge at `h7` into another issue's branch, and its close without merging at `h7`. -/
def mergeEvent : Event := merged "h7" true
def closeEvent : Event := closed "h7"

def mergedForever : State → Event → State × List Effect := foreverAt mergeEvent
def closedForever : State → Event → State × List Effect := foreverAt closeEvent

theorem forever_at (e : Event) : foreverAt e (heldAt e) e = foreverOut e := by
  simp only [foreverAt, and_self, ↓reduceIte]

<<<<<<< worktree
/-- The facts the refutations read, at the event `e`: it is the implementing gate's own event (no cause, so no review),
own at `heldAt e` and names task `a`, at index 0, which is held at `h2` (judged: implementing, its steps not passed,
its step's row, the implementer's, holding the completion); the tree does not linger; the pull request is merged or
closed, and settled against `h2`; the task's work is not on main (LEGION 20:12Z: neither is `a` on main nor did the pull
request merge to main); the plant's answer is not the refusal, and leaves `a` no next move. -/
||||||| base
/-- The facts the refutations read, at the event `e`: it is own and names task `a`, at index 0, which does not stand as
on main and is held at `h2`; the tree does not linger; the pull request is merged or closed, and settled against `h2`;
the task's work is not on main (LEGION 20:12Z: neither is `a` on main nor did the pull request merge to main); the
plant's answer is not the refusal, and leaves `a` no next move. -/
=======
/-- The facts the refutations read, at the event `e`: it is own at `heldAt e` and names task `a`, at index 0, which is
held at `h2` (judged: implementing, its steps not passed, its implementer's row holding the completion); the tree does
not linger; the pull request is merged or closed, and settled against `h2`; the task's work is not on main (LEGION
20:12Z: neither is `a` on main nor did the pull request merge to main); the plant's answer is not the refusal, and
leaves `a` no next move. -/
>>>>>>> main854
def Facts (e : Event) : Prop :=
<<<<<<< worktree
  e.pullRequest.cause = "" ∧
    PullRequestRules.Own (heldAt e) e.pullRequest ∧ PullRequestRules.namedTask (heldAt e) e.pullRequest = some 0 ∧
    PullRequestRules.Judged ((heldAt e).tasks.getD 0 default) (stepRow (heldAt e) ((heldAt e).tasks.getD 0 default)) ∧
    (heldAt e).lingers = false ∧
||||||| base
  e.pullRequest.own = true ∧ PullRequestRules.namedTask held e.pullRequest = some 0 ∧
    ¬ PullRequestRules.StandsOnMain (held.tasks.getD 0 default) ∧
    PullRequestRules.Judged (held.tasks.getD 0 default) (stepRow held (held.tasks.getD 0 default)) ∧
    held.lingers = false ∧
=======
  PullRequestRules.Own (heldAt e) e.pullRequest ∧ PullRequestRules.namedTask (heldAt e) e.pullRequest = some 0 ∧
    PullRequestRules.Judged ((heldAt e).tasks.getD 0 default) (stepRow (heldAt e) ((heldAt e).tasks.getD 0 default)) ∧
    (heldAt e).lingers = false ∧
>>>>>>> main854
    (e.pullRequest.pullRequest.state = PullRequestMerged ∨ e.pullRequest.pullRequest.state = PullRequestClosed) ∧
    PullRequestRules.SettledAt e.pullRequest.pullRequest (stepRow (heldAt e) ((heldAt e).tasks.getD 0 default)).commit ∧
    ¬ PullRequestRules.WorkOnMain ((heldAt e).tasks.getD 0 default) e.pullRequest ∧
    foreverOut e ≠ PullRequestRules.refused (heldAt e) 300 e.pullRequest 0 ((heldAt e).tasks.getD 0 default)
      (stepRow (heldAt e) ((heldAt e).tasks.getD 0 default)) ∧
    ¬ HasNextMove (foreverOut e).1 ((heldAt e).tasks.getD 0 default).id ((heldAt e).tasks.getD 0 default).«at»

instance (e : Event) : Decidable (Facts e) := by unfold Facts; infer_instance

theorem facts : Facts mergeEvent ∧ Facts closeEvent := by
  decide +kernel

/-- A plant at an event of time 300 whose facts hold does not end the hold. -/
theorem refutes_ends_of {e : Event} (he : e = NewPullRequest 300 e.pullRequest) (hf : Facts e) :
    ¬ HoldEndsRule (foreverAt e) := by
  intro h
<<<<<<< worktree
  obtain ⟨hc, ho, hn, hJ, hl, hm, hS, hW, hne, -⟩ := hf
  have hcr : e.pullRequest.cause ≠ CauseReview := by rw [hc]; decide
  have h1 := h (heldAt e) 300 e.pullRequest 0 ho hcr (by rw [hc]; exact roundOnly_gate) hn hJ hl hm
  rw [← he, forever_at, RoundRules.ite_t hS, RoundRules.ite_f hW] at h1
||||||| base
  obtain ⟨ho, hn, hM, hJ, hl, hm, hS, hW, hp, hne, -⟩ := hf
  have hnp : ¬ (stepsPassed (held.tasks.getD 0 default) = true) := by rw [hp]; decide
  have h1 := h held 300 e.pullRequest 0 ho hn hM hJ hl hm
  rw [← he, forever_at, RoundRules.ite_t hS, RoundRules.ite_f hnp, RoundRules.ite_f hW] at h1
=======
  obtain ⟨ho, hn, hJ, hl, hm, hS, hW, hne, -⟩ := hf
  have h1 := h (heldAt e) 300 e.pullRequest 0 ho hn hJ hl hm
  rw [← he, forever_at, RoundRules.ite_t hS, RoundRules.ite_f hW] at h1
>>>>>>> main854
  exact hne h1

/-- A plant at an event of time 300 whose facts hold is not the rule's answer. -/
theorem refutes_rule_of {e : Event} (he : e = NewPullRequest 300 e.pullRequest) (hk : e.kind = EventPullRequest)
    (hf : Facts e) : ¬ PullRequestEventRule (foreverAt e) := by
  intro h
<<<<<<< worktree
  obtain ⟨hc, ho, hn, hJ, hl, hm, hS, hW, hne, -⟩ := hf
  have hcr : e.pullRequest.cause ≠ CauseReview := by rw [hc]; decide
  have hs : step (heldAt e) (NewPullRequest 300 e.pullRequest) =
      PullRequestRules.refused (heldAt e) 300 e.pullRequest 0 ((heldAt e).tasks.getD 0 default)
        (stepRow (heldAt e) ((heldAt e).tasks.getD 0 default)) := by
    rw [hold_ends_rule (heldAt e) 300 e.pullRequest 0 ho hcr (by rw [hc]; exact roundOnly_gate) hn hJ hl hm,
      RoundRules.ite_t hS, RoundRules.ite_f hW]
  have h1 := h (heldAt e) e hk hc
  rw [← pull_request_event_rule (heldAt e) e hk hc, forever_at, he] at h1
||||||| base
  obtain ⟨ho, hn, hM, hJ, hl, hm, hS, hW, hp, hne, -⟩ := hf
  have hnp : ¬ (stepsPassed (held.tasks.getD 0 default) = true) := by rw [hp]; decide
  have hs : step held (NewPullRequest 300 e.pullRequest) =
      PullRequestRules.refused held 300 e.pullRequest 0 (held.tasks.getD 0 default)
        (stepRow held (held.tasks.getD 0 default)) := by
    rw [hold_ends_rule held 300 e.pullRequest 0 ho hn hM hJ hl hm, RoundRules.ite_t hS, RoundRules.ite_f hnp,
      RoundRules.ite_f hW]
  have h1 := h held e hk
  rw [← pull_request_event_rule held e hk, forever_at, he] at h1
=======
  obtain ⟨ho, hn, hJ, hl, hm, hS, hW, hne, -⟩ := hf
  have hs : step (heldAt e) (NewPullRequest 300 e.pullRequest) =
      PullRequestRules.refused (heldAt e) 300 e.pullRequest 0 ((heldAt e).tasks.getD 0 default)
        (stepRow (heldAt e) ((heldAt e).tasks.getD 0 default)) := by
    rw [hold_ends_rule (heldAt e) 300 e.pullRequest 0 ho hn hJ hl hm, RoundRules.ite_t hS, RoundRules.ite_f hW]
  have h1 := h (heldAt e) e hk
  rw [← pull_request_event_rule (heldAt e) e hk, forever_at, he] at h1
>>>>>>> main854
  exact hne (h1.trans hs)

/-- A plant at an event of time 300 whose facts hold leaves the held task no next move. -/
theorem refutes_next_move_of {e : Event} (he : e = NewPullRequest 300 e.pullRequest) (hf : Facts e) :
    ¬ NextMoveAfterEnd (foreverAt e) := by
  intro h
<<<<<<< worktree
  obtain ⟨hc, ho, hn, hJ, hl, -, hS, hW, -, hno⟩ := hf
  have hcr : e.pullRequest.cause ≠ CauseReview := by rw [hc]; decide
  have h1 := h (heldAt e) 300 e.pullRequest 0 ho hcr (by rw [hc]; exact roundOnly_gate) hn hJ hl hS hW
||||||| base
  obtain ⟨ho, hn, hM, hJ, hl, -, hS, hW, hp, -, hno⟩ := hf
  have h1 := h held 300 e.pullRequest 0 ho hn hM hJ hl hp hS hW
=======
  obtain ⟨ho, hn, hJ, hl, -, hS, hW, -, hno⟩ := hf
  have h1 := h (heldAt e) 300 e.pullRequest 0 ho hn hJ hl hS hW
>>>>>>> main854
  rw [← he, forever_at] at h1
  exact hno h1

theorem refutes_ends_merged : ¬ HoldEndsRule mergedForever := refutes_ends_of rfl facts.1
theorem refutes_ends_closed : ¬ HoldEndsRule closedForever := refutes_ends_of rfl facts.2
theorem refutes_rule_merged : ¬ PullRequestEventRule mergedForever := refutes_rule_of rfl rfl facts.1
theorem refutes_rule_closed : ¬ PullRequestEventRule closedForever := refutes_rule_of rfl rfl facts.2
theorem refutes_next_move_merged : ¬ NextMoveAfterEnd mergedForever := refutes_next_move_of rfl facts.1
theorem refutes_next_move_closed : ¬ NextMoveAfterEnd closedForever := refutes_next_move_of rfl facts.2

/-- The controls: at each event the copy owes the implementer at place 2 with the refusal's words and leaves `a` a next
move, and the plant answers with nothing and leaves `a` none; at the merged head `h2` a plant is the copy, which moves
`a` to place 3. -/
theorem controls :
    HasNextMove (step (heldAt mergeEvent) mergeEvent).1 "a" 2 ∧
      ¬ HasNextMove (mergedForever (heldAt mergeEvent) mergeEvent).1 "a" 2 ∧
      ((step (heldAt mergeEvent) mergeEvent).2.getD 0 default).owe.reason = mergedIntoIssueWords ∧
      (mergedForever (heldAt mergeEvent) mergeEvent).2 = [] ∧
      HasNextMove (step (heldAt closeEvent) closeEvent).1 "a" 2 ∧
      ¬ HasNextMove (closedForever (heldAt closeEvent) closeEvent).1 "a" 2 ∧
      ((step (heldAt closeEvent) closeEvent).2.getD 0 default).owe.reason = closedPullRequestWords "a" (closedAt "h7") ∧
      (closedForever (heldAt closeEvent) closeEvent).2 = [] ∧
      mergedForever (heldAt (merged "h2" true)) (merged "h2" true) = step (heldAt (merged "h2" true)) (merged "h2" true) ∧
      (step (heldAt (merged "h2" true)) (merged "h2" true)).1.tasks.map (·.«at») = [3] := by
  decide +kernel

/-- info: 'Workflow.Faults.HeldForever.facts' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms facts
/-- info: 'Workflow.Faults.HeldForever.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms controls
/-- info: 'Workflow.Faults.HeldForever.refutes_ends_merged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_ends_merged
/-- info: 'Workflow.Faults.HeldForever.refutes_ends_closed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_ends_closed
/-- info: 'Workflow.Faults.HeldForever.refutes_rule_merged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_rule_merged
/-- info: 'Workflow.Faults.HeldForever.refutes_rule_closed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_rule_closed
/-- info: 'Workflow.Faults.HeldForever.refutes_next_move_merged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_next_move_merged
/-- info: 'Workflow.Faults.HeldForever.refutes_next_move_closed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_next_move_closed

end Workflow.Faults.HeldForever
