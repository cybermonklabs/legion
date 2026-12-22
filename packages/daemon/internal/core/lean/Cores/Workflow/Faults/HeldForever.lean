import Cores.Workflow.HeldCompletion

/-!
# HeldForever: a held completion that its pull request's merge at another head, or its close, leaves held

The copy at `origin/infra-6532/held-completion` 13d96646 changed nothing but the pull request at an own pull request
event that merged the pull request at another head than a held completion's commit, or closed it without merging:
the completion stayed held, and since such a pull request changes no more (a reopen is a new pull request), no later
event moved its task. LEGION ruled at 2026-12-18 16:29Z and 17:48Z that the merge and the close end the hold as the
refusal the completion would have had, and that the implementer's start is owed again.

`foreverAt e` is `Workflow.step` except at `heldAt`, the held completion at `h2` with pull request #42 still open at
`h2`, and the event `e`, where it records the pull request without moving the task. Two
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

/-- The already recorded pull request has the same identity as each webhook, not its new state or head. -/
def heldAt : State := atPullRequest held (openAt "h2")

/-- The earlier answer at `heldAt` and the event `e`: the pull request recorded, the completion still held. -/
def foreverOut (e : Event) : State × List Effect := (PullRequestRules.recorded heldAt e.pullRequest, [])

/-- The plant at the event `e`. -/
def foreverAt (e : Event) (s : State) (e' : Event) : State × List Effect :=
  if s = heldAt ∧ e' = e then foreverOut e else step s e'

/-- #42's merge at `h7` into another issue's branch, and its close without merging at `h7`. -/
def mergeEvent : Event := merged "h7" true
def closeEvent : Event := closed "h7"

def mergedForever : State → Event → State × List Effect := foreverAt mergeEvent
def closedForever : State → Event → State × List Effect := foreverAt closeEvent

theorem forever_at (e : Event) : foreverAt e heldAt e = foreverOut e := by
  simp only [foreverAt, and_self, ↓reduceIte]

/-- The merge or close names held task `a` on its own pull request, settled against `h2` and not on main. The plant
does not issue the refusal and leaves no next move. -/
def Facts (e : Event) : Prop :=
  PullRequestRules.Own heldAt e.pullRequest ∧ PullRequestRules.namedTask heldAt e.pullRequest = some 0 ∧
    PullRequestRules.Judged (heldAt.tasks.getD 0 default) (stepRow heldAt (heldAt.tasks.getD 0 default)) ∧
    heldAt.lingers = false ∧
    (e.pullRequest.pullRequest.state = PullRequestMerged ∨ e.pullRequest.pullRequest.state = PullRequestClosed) ∧
    PullRequestRules.SettledAt e.pullRequest.pullRequest (stepRow heldAt (heldAt.tasks.getD 0 default)).commit ∧
    ¬ PullRequestRules.WorkOnMain (heldAt.tasks.getD 0 default) e.pullRequest ∧
    foreverOut e ≠ PullRequestRules.refused heldAt 300 e.pullRequest 0 (heldAt.tasks.getD 0 default)
      (stepRow heldAt (heldAt.tasks.getD 0 default)) ∧
    ¬ HasNextMove (foreverOut e).1 (heldAt.tasks.getD 0 default).id (heldAt.tasks.getD 0 default).«at»

instance (e : Event) : Decidable (Facts e) := by unfold Facts; infer_instance

theorem facts : Facts mergeEvent ∧ Facts closeEvent := by
  decide +kernel

private theorem namesNoGroup {e : Event} (hn : PullRequestRules.namedTask heldAt e.pullRequest = some 0) :
    PullRequestRules.NamesNoGroup heldAt e.pullRequest := by
  intro ti hti
  have ht : ti = 0 := Option.some.inj (hti.symm.trans hn)
  subst ti
  decide +kernel

/-- A plant at an event of time 300 whose facts hold does not end the hold. -/
theorem refutes_ends_of {e : Event} (he : e = NewPullRequest 300 e.pullRequest) (hf : Facts e) :
    ¬ HoldEndsRule (foreverAt e) := by
  intro h
  obtain ⟨ho, hn, hJ, hl, hm, hS, hW, hne, -⟩ := hf
  have h1 := h heldAt 300 e.pullRequest 0 (namesNoGroup hn) ho hn hJ hl hm
  rw [← he, forever_at, RoundRules.ite_t hS, RoundRules.ite_f hW] at h1
  exact hne h1

/-- A plant at an event of time 300 whose facts hold is not the rule's answer. -/
theorem refutes_rule_of {e : Event} (he : e = NewPullRequest 300 e.pullRequest) (hk : e.kind = EventPullRequest)
    (hf : Facts e) : ¬ PullRequestEventRule (foreverAt e) := by
  intro h
  obtain ⟨ho, hn, hJ, hl, hm, hS, hW, hne, -⟩ := hf
  have hg := namesNoGroup hn
  have hs : step heldAt (NewPullRequest 300 e.pullRequest) =
      PullRequestRules.refused heldAt 300 e.pullRequest 0 (heldAt.tasks.getD 0 default)
        (stepRow heldAt (heldAt.tasks.getD 0 default)) := by
    rw [hold_ends_rule heldAt 300 e.pullRequest 0 hg ho hn hJ hl hm, RoundRules.ite_t hS, RoundRules.ite_f hW]
  have h1 := rule_determines h pull_request_event_rule heldAt e hk hg
  rw [forever_at, he] at h1
  exact hne (h1.trans hs)

/-- A plant at an event of time 300 whose facts hold leaves the held task no next move. Its answer emits nothing, so
every effect it emits has an id above 0. -/
theorem refutes_next_move_of {e : Event} (he : e = NewPullRequest 300 e.pullRequest) (hf : Facts e) :
    ¬ NextMoveAfterEnd (foreverAt e) := by
  intro h
  obtain ⟨ho, hn, hJ, hl, -, hS, hW, -, hno⟩ := hf
  have hpos : Progress.IdsPositive (foreverAt e heldAt (NewPullRequest 300 e.pullRequest)).2 := by
    rw [← he, forever_at]
    simp [Progress.IdsPositive, foreverOut]
  have h0 : 0 ≤ heldAt.lastEffect.toInt := by decide +kernel
  have h1 := h heldAt 300 e.pullRequest 0 (namesNoGroup hn) ho hn hJ hl hS hW hpos h0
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
    HasNextMove (step heldAt mergeEvent).1 "a" 2 ∧
      ¬ HasNextMove (mergedForever heldAt mergeEvent).1 "a" 2 ∧
      ((step heldAt mergeEvent).2.getD 0 default).owe.reason = mergedIntoIssueWords ∧
      (mergedForever heldAt mergeEvent).2 = [] ∧
      HasNextMove (step heldAt closeEvent).1 "a" 2 ∧
      ¬ HasNextMove (closedForever heldAt closeEvent).1 "a" 2 ∧
      ((step heldAt closeEvent).2.getD 0 default).owe.reason = closedPullRequestWords "a" (closedAt "h7") ∧
      (closedForever heldAt closeEvent).2 = [] ∧
      mergedForever heldAt (merged "h2" true) = step heldAt (merged "h2" true) ∧
      (step heldAt (merged "h2" true)).1.tasks.map (·.«at») = [3] := by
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
