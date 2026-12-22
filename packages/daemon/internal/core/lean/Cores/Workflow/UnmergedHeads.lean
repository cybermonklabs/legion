import Cores.Workflow.HeldCompletion

/-!
# The heads the close carries to the next change: passed heads and held commits on no merged head

LEGION's decision of 2026-12-18 15:49Z (INFRA-3570, on ProgressProof's `mainGate`): an issue is never closed over a
task's head that no merged head of the issue holds, since a close over it loses work (R16); it moves on to a next change
whose input is that head (R22). The close core states it over its new fact, `Facts.unmerged`
(`origin/infra-6532/close-unmerged-head` d9c54162, `Close/Rules.lean:103-106`): "each task of the plan in force whose
passed head is an ancestor of no merged head of the issue, in plan order: the loader's input
(`record.CloseFacts.Unmerged`, which no Go reads yet)". Its judge never closes over a non-empty list
(`Close.Unmerged.ruled_no_close_unmerged`, `Close/Unmerged.lean:41`) and, with no change open, starts the next change
carrying it (`Close.Unmerged.unmerged_starts_change`, `:91`).

LEGION's ruling of 2026-12-18 20:12Z adds a head: a held completion whose own pull request a person merges to main at
another head ends the hold by applying the task's step as work on main, its passed head the merged head
(`applyOnMain`), and the held commit `c`, on no merged head, is carried to the next change as an unmerged head. The copy
keeps `c` in the implementer's row (`Row.commit`; the record's `phases.handoff_commit` of the task's implementer, which
`applyOnMain` does not clear), so the close's fact reads it there.

**The loader contract for `Facts.unmerged`, with the 20:12Z clause.** In plan order, one entry per task of the plan in
force:

1. a task whose steps passed and whose passed head no merged head holds: `(task, passed head)` (15:49Z; the copy's
   reading is `passedUnmerged`, part 1's `unmergedHeads` of `origin/infra-6532/main-gate` 2fb471c5,
   `Witnesses/MainGateRoute.lean:156`, verbatim);
2. a task whose own pull request merged to main at another head than its implementer's completion commit `c`, `c` set,
   where no merged head holds `c`: `(task, c)` (20:12Z; `heldUnmerged`).

The two are disjoint: the first needs the task off main, the second its own pull request merged to main. The copy sees a
merged head hold a head only as a merged task's own head or a join it recorded (trusted ancestry reads,
`record/plan.go:326-328`); the loader asks GitHub (`ghbranch.Holds`).

- `unmergedHeads` is that reading of the close's fact off a workflow state. On a state with no held commit it is part 1's
  list (`passed_only_agrees`), so part 1's witness `route_ends_merged` (`unmergedHeads r5 = [("t", "h1")]`) holds of it
  unchanged: its merged task `m` has no implementer.
- `ListsHeldCommit` states clause 2 over a reading; `unmergedHeads_lists_held` proves it of `unmergedHeads`.
- `passedOnly`, the 15:49Z reading alone, is the planted fault: `refutes_passed_only` refutes it at the joined witness.
- `Witness`: the joined route. A completion held at `h2` with no pull request known; a person merges the task's own pull
  request to main at `h7` (the engine's write); its event ends the hold as work on main; the issue's close
  (`Settle`, `AgentAvailable`) is a fixpoint of the task's place, and the close's fact read off the state is
  `[("a", "h2")]`, which the close refuses (`ruled_no_close_unmerged`: `f.unmerged ≠ []`) and the next change carries
  (`unmerged_starts_change`). Its controls: at the merged head `h2` itself nothing is carried, and before the merge
  nothing is.
-/

namespace Workflow.UnmergedHeads

open Workflow

/-- The commit of `u`'s implementer's completion, as the implementer's row holds it (the record's
`phases.handoff_commit`). -/
def heldCommit (s : State) (u : Task) : String :=
  (rowAt s.rows u.id (rolePlace u Implementer) Implementer).commit

/-- Clause 1 (LEGION 15:49Z, part 1's reading verbatim): `u`'s steps passed and its passed head is on no merged head: it
is not on main, and no task whose own pull request merged to main joined it at that head. -/
def passedUnmerged (s : State) (u : Task) : Bool :=
  stepsPassed u && u.passedHead != "" && !onMain u &&
    !s.tasks.any (fun m => onMainByOwnPullRequest m && headOf m.joinedInputs u.id == u.passedHead)

/-- Clause 2 (LEGION 20:12Z): `u`'s own pull request merged to main at another head than its implementer's completion
commit, which is set, and no merged head holds that commit: no task whose own pull request merged to main stands at
it, or joined `u` at it. -/
def heldUnmerged (s : State) (u : Task) : Bool :=
  onMainByOwnPullRequest u && heldCommit s u != "" && heldCommit s u != u.pullHead &&
    !s.tasks.any (fun m => onMainByOwnPullRequest m &&
      (m.pullHead == heldCommit s u || headOf m.joinedInputs u.id == heldCommit s u))

/-- The close's `unmerged` fact read off a workflow state by its loader contract, in plan order. -/
def unmergedHeads (s : State) : List (String × String) :=
  s.tasks.filterMap fun u =>
    if passedUnmerged s u then some (u.id, u.passedHead)
    else if heldUnmerged s u then some (u.id, heldCommit s u)
    else none

/-- The 15:49Z reading alone (part 1's `unmergedHeads`): the planted fault of a loader that does not read held
commits. -/
def passedOnly (s : State) : List (String × String) :=
  (s.tasks.filter (passedUnmerged s)).map fun u => (u.id, u.passedHead)

/-- Clause 2 over a reading `f` of the close's fact: each task of the state whose held commit is unmerged is listed with
it. -/
def ListsHeldCommit (f : State → List (String × String)) : Prop :=
  ∀ s u, u ∈ s.tasks → heldUnmerged s u = true → (u.id, heldCommit s u) ∈ f s

/-- A task whose held commit is unmerged is on main, so clause 1 does not list it. -/
theorem passed_of_held {s : State} {u : Task} (h : heldUnmerged s u = true) : passedUnmerged s u = false := by
  have ho : onMainByOwnPullRequest u = true := by
    unfold heldUnmerged at h
    simp only [Bool.and_eq_true] at h
    exact h.1.1.1
  unfold passedUnmerged
  have hm : onMain u = true := by unfold onMain; rw [ho]; rfl
  rw [hm]
  simp

/-- `unmergedHeads` lists every unmerged held commit. -/
theorem unmergedHeads_lists_held : ListsHeldCommit unmergedHeads := by
  intro s u hu hh
  unfold unmergedHeads
  rw [List.mem_filterMap]
  exact ⟨u, hu, by rw [passed_of_held hh, hh]; rfl⟩

/-- Over any list of tasks none of whose held commits is unmerged, the reading's entries are clause 1's. -/
theorem filterMap_agrees (s : State) (l : List Task) (h : ∀ u ∈ l, heldUnmerged s u = false) :
    l.filterMap (fun u => if passedUnmerged s u then some (u.id, u.passedHead)
      else if heldUnmerged s u then some (u.id, heldCommit s u) else none) =
      (l.filter (passedUnmerged s)).map fun u => (u.id, u.passedHead) := by
  induction l with
  | nil => rfl
  | cons u l ih =>
    have hu : heldUnmerged s u = false := h u (by simp)
    have hl := ih (fun v hv => h v (by simp [hv]))
    cases hp : passedUnmerged s u
    · simp [List.filter_cons, hp, hu, hl]
    · simp [List.filterMap_cons, hp, hu, hl]

/-- Where no task's held commit is unmerged, `unmergedHeads` is the 15:49Z reading. -/
theorem passed_only_agrees (s : State) (h : ∀ u ∈ s.tasks, heldUnmerged s u = false) :
    unmergedHeads s = passedOnly s :=
  filterMap_agrees s s.tasks h

/-! ## The joined witness -/

namespace Witness

open Workflow.Witness HeldCompletion.Cases

/-- The close of a fact with no engine write and no hand-off (`HeldRelease.closeFact`): `Settle`, then `AgentAvailable`
at the issue's generation. -/
def closeFact (s : State) («at» : Core.Time) : State :=
  let s1 := (step s (NewSettle «at»)).1
  (step s1 (NewAgentAvailable «at» s1.generation)).1

/-- The engine's write of a person's merge of `a`'s own pull request #42 to main at `head`: the task's pull request
state and head as the record holds them, and #42 merged at `head` as the loader reads it into State.PullRequest
(INFRA-6532's slice S1: so #42's event is `a`'s own). -/
def mergedToMainAt (s : State) (head : String) : State :=
  { s with pullRequest := mergedAt head false,
           tasks := s.tasks.map fun u => { u with pullState := PullRequestMerged, pullHead := head } }

/-- `a` at its implementing step, no pull request known; its implementer's completion at `h2` is held (`held`); a
person merges #42 to main at `h7`; its event ends the hold; then the issue's close. -/
def r1 : State := held
def r2 : State := mergedToMainAt r1 "h7"
def r3 : State × List Effect := step r2 (merged "h7" false)
def r4 : State := closeFact r3.1 400

/-- **A held completion whose pull request merges to main at another head is carried to the next change.** The hold
ends as work on main: no refusal, `a` moves on with its passed head `h7`, and its implementer's row keeps `h2`; the close
is a fixpoint of `a`'s place; and the close's fact read off the state, before and after the close, is `[("a", "h2")]`,
which the close refuses (`Close.Unmerged.ruled_no_close_unmerged`) and the next change carries
(`Close.Unmerged.unmerged_starts_change`). The 15:49Z reading alone lists nothing there. -/
theorem held_merged_carried :
    (r3.2.all fun f => f.kind != EffectRefuse) = true ∧
      (r3.1.tasks.map fun u => (u.«at», u.passedHead)) = r1.tasks.map (fun u => (u.«at» + 1, "h7")) ∧
      heldCommit r3.1 (r3.1.tasks.getD 0 default) = "h2" ∧
      unmergedHeads r3.1 = [("a", "h2")] ∧ unmergedHeads r4 = [("a", "h2")] ∧
      r4.tasks.map (·.«at») = r3.1.tasks.map (·.«at») ∧
      passedOnly r3.1 = [] := by
  decide +kernel

/-- The controls: merged to main at the completion's own head `h2`, the completion applies and nothing is carried;
before the merge, the held completion is carried nowhere. -/
theorem controls :
    unmergedHeads (step (mergedToMainAt r1 "h2") (merged "h2" false)).1 = [] ∧
      (step (mergedToMainAt r1 "h2") (merged "h2" false)).1.tasks.map (·.«at») = r1.tasks.map (·.«at» + 1) ∧
      unmergedHeads r1 = [] := by
  decide +kernel

end Witness

/-- The 15:49Z reading alone does not list a held commit on no merged head. -/
theorem refutes_passed_only : ¬ ListsHeldCommit passedOnly := by
  intro h
  have hh : heldUnmerged Witness.r3.1 (Witness.r3.1.tasks.getD 0 default) = true := by decide +kernel
  have hu : Witness.r3.1.tasks.getD 0 default ∈ Witness.r3.1.tasks := by decide +kernel
  have hm := h _ _ hu hh
  have hn : passedOnly Witness.r3.1 = [] := by decide +kernel
  rw [hn] at hm
  exact absurd hm (List.not_mem_nil)

/-- info: 'Workflow.UnmergedHeads.unmergedHeads_lists_held' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unmergedHeads_lists_held
/-- info: 'Workflow.UnmergedHeads.passed_only_agrees' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms passed_only_agrees
/-- info: 'Workflow.UnmergedHeads.refutes_passed_only' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_passed_only
/-- info: 'Workflow.UnmergedHeads.Witness.held_merged_carried' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Witness.held_merged_carried
/-- info: 'Workflow.UnmergedHeads.Witness.controls' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms Witness.controls

end Workflow.UnmergedHeads
