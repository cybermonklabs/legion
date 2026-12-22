import Cores.Workflow.HeldCompletion

/-!
# The heads the close carries to the next change: passed heads and held commits on no merged head

The close must not lose a task's work that no merged head holds. Its loader supplies such
heads to `Close.Rules.Facts.unmerged`; the judge holds the close, and the next change carries
those heads as inputs.

The loader returns one entry per distinct unmerged head, in plan order, under the first task
that names it. A candidate is a task's passed head (`passedUnmerged`) or its implementer's
held commit when that task's own pull request merged at another head (`heldUnmerged`). The
copy reads the own pull request on each task and the completion row by task ID. It represents
ancestry by recorded joins; Go reads it from GitHub.

`unmergedHeads_first` gives the first task for each head and `unmergedHeads_distinct` excludes
duplicate head entries. `unmergedHeads_lists_held` requires a held commit to appear under its
first task, not under every task that names it. `passedOnly` omits held commits but still
deduplicates; its witness fails when the task's merge did not include the held commit.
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

/-- Unmerged candidates in plan order, before collapsing tasks that name the same commit. -/
def candidates (s : State) : List (String × String) :=
  s.tasks.filterMap fun u =>
    if passedUnmerged s u then some (u.id, u.passedHead)
    else if heldUnmerged s u then some (u.id, heldCommit s u)
    else none

private def firstHeads (seen : List String) : List (String × String) → List (String × String)
  | [] => []
  | x :: xs =>
    if x.2 ∈ seen then firstHeads seen xs else x :: firstHeads (x.2 :: seen) xs

def unmergedHeads (s : State) : List (String × String) := firstHeads [] (candidates s)

/-- The planted fault: it deduplicates passed heads, but never reads held commits. -/
def passedOnly (s : State) : List (String × String) :=
  firstHeads [] ((s.tasks.filter (passedUnmerged s)).map fun u => (u.id, u.passedHead))

/-- A held commit on no merged head must appear under its first candidate's task. -/
def ListsHeldCommit (f : State → List (String × String)) : Prop :=
  ∀ s u, u ∈ s.tasks → heldUnmerged s u = true →
    ∃ entry, (candidates s).find? (·.2 == heldCommit s u) = some entry ∧ entry ∈ f s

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

private theorem find_firstHeads (head : String) (seen : List String)
    (xs : List (String × String)) :
    (firstHeads seen xs).find? (·.2 == head) =
      if head ∈ seen then none else xs.find? (·.2 == head) := by
  induction xs generalizing seen with
  | nil => simp [firstHeads]
  | cons x xs ih =>
    by_cases he : x.2 = head
    · subst head
      by_cases hx : x.2 ∈ seen <;> simp [firstHeads, *]
    · have hne : head ≠ x.2 := Ne.symm he
      by_cases hx : x.2 ∈ seen <;> simp [firstHeads, *]

theorem unmergedHeads_first (s : State) (head : String) :
    (unmergedHeads s).find? (·.2 == head) = (candidates s).find? (·.2 == head) := by
  simp [unmergedHeads, find_firstHeads]

private theorem firstHeads_distinct (seen : List String) (xs : List (String × String)) :
    ((firstHeads seen xs).map Prod.snd).Nodup := by
  induction xs generalizing seen with
  | nil => simp [firstHeads]
  | cons x xs ih =>
    by_cases hx : x.2 ∈ seen
    · simpa [firstHeads, hx] using ih seen
    · simp only [firstHeads, ite_eq_right hx, List.map_cons, List.nodup_cons]
      refine ⟨?_, ih (x.2 :: seen)⟩
      intro hm
      obtain ⟨y, hy, he⟩ := List.mem_map.mp hm
      have hn : (firstHeads (x.2 :: seen) xs).find? (·.2 == x.2) = none := by
        simpa using find_firstHeads x.2 (x.2 :: seen) xs
      have hh := List.find?_eq_none.1 hn y hy
      simp [he] at hh

theorem unmergedHeads_distinct (s : State) : ((unmergedHeads s).map Prod.snd).Nodup :=
  firstHeads_distinct [] (candidates s)

theorem unmergedHeads_lists_held : ListsHeldCommit unmergedHeads := by
  intro s u hu hh
  have hm : (u.id, heldCommit s u) ∈ candidates s := by
    unfold candidates
    rw [List.mem_filterMap]
    exact ⟨u, hu, by rw [passed_of_held hh, hh]; rfl⟩
  cases hf : (candidates s).find? (·.2 == heldCommit s u) with
  | none =>
    have hn := List.find?_eq_none.1 hf _ hm
    simp at hn
  | some entry =>
    have hFirst : (unmergedHeads s).find? (·.2 == heldCommit s u) = some entry :=
      (unmergedHeads_first s (heldCommit s u)).trans hf
    exact ⟨entry, rfl, List.mem_of_find?_eq_some hFirst⟩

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
    · simp [hp, hu, hl]
    · simp [hp, hl]

/-- With no held commit on the list, only the distinct passed heads remain. -/
theorem passed_only_agrees (s : State) (h : ∀ u ∈ s.tasks, heldUnmerged s u = false) :
    unmergedHeads s = passedOnly s :=
  congrArg (firstHeads []) (filterMap_agrees s s.tasks h)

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


/-- `TestTheCloseReadNamesEachPassedHeadNoMergedHeadHolds`: `u` passed at `c`'s head,
so their shared head is listed once, under whichever task comes first. -/
theorem duplicate_passed_head_keeps_first :
    let c : Task := { (default : Task) with id := "c", state := TaskPassed, passedHead := "hc" }
    let u : Task := { c with id := "u" }
    let t : Task := { c with id := "t", passedHead := "h1" }
    unmergedHeads { r1 with tasks := [c, t, u] } = [("c", "hc"), ("t", "h1")] ∧
    unmergedHeads { r1 with tasks := [u, t, c] } = [("u", "hc"), ("t", "h1")] := by
  decide +kernel

/-- `TestTheCloseReadJoinsEachTaskToItsOwnPullRequestByID`: only `a-b`'s completion row
supplies a held commit, whichever order the merged tasks appear in. -/
theorem held_commit_follows_task_id :
    let template := r3.1.tasks.getD 0 default
    let a : Task := { template with id := "a0", pullHead := "h0" }
    let b : Task := { template with id := "a-b" }
    let held := rowAt r3.1.rows template.id (rolePlace template Implementer) Implementer
    let row := { held with task := b.id }
    unmergedHeads { r3.1 with tasks := [a, b], rows := [row] } = [("a-b", "h2")] ∧
    unmergedHeads { r3.1 with tasks := [b, a], rows := [row] } = [("a-b", "h2")] := by
  decide +kernel
end Witness

/-- The 15:49Z reading alone does not list a held commit on no merged head. -/
theorem refutes_passed_only : ¬ ListsHeldCommit passedOnly := by
  intro h
  have hh : heldUnmerged Witness.r3.1 (Witness.r3.1.tasks.getD 0 default) = true := by decide +kernel
  have hu : Witness.r3.1.tasks.getD 0 default ∈ Witness.r3.1.tasks := by decide +kernel
  obtain ⟨entry, -, hm⟩ := h _ _ hu hh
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
