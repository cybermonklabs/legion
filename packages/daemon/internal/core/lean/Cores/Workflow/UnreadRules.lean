import Cores.Workflow.LackingRules

/-!
# A passed task the settle cannot read returns as one whose read lacks an input

LEGION's decision of 2026-12-17 06:33Z (INFRA-3570, after cybermonklabs/legion#9982): a passed task that cannot be read
because its place has no run in the current generation returns to its implementation step through the ordinary start,
as a passed task whose own-head read lacks an input does.

`State.runs` holds the runs of the issue's current generation alone (the runner's `runs`,
`corerun/workflowcore/load.go`), and a re-admission that carries the plan (`record.CarryPlan` with `carried`) copies a
passed task with its place and its joined head but no run. The read of a task's head names the entry of its run at its
place (`queueAttestationRead`), so no read of such a task is ever asked. Before the decision it waited forever: not
done (no read of its own head stands, so `passedHeadCurrent` is false), not returned (`readLacksInput` needs a read
that stands), and its read never asked; a `Settle` left the state as it was (`Faults/UnreadWaits.lean`).

- `unread_returns`: over every stepping whose tasks keep the rows' contract, a task in `UnreadCase` (the plan attests,
  the tree does not linger, it passed, it implements, its needs are done, no read of its own current head stands, no
  run of it at its place stands, and its own pull request did not merge to main) is returned by the settle's last pass
  to its last implementation step, its count of returns raised, entered there with its start owed or held
  (`ReturnsUnread`): it is never left waiting.
- `returnsLacking_iff`, `cases_disjoint` and `returnLacking_frame`: every other case of the pass is as it was. The pass
  returns a task exactly where the pass before the decision (`lackingPass`, whose case is `lackingCase`: LEGION's
  decisions of 2026-12-16 22:36Z and 22:53Z) returns it, or where it is in the new case (`unreadCase`), and the two
  cases never meet; from every stepping no task of which is in the new case, the pass is the pass before, state and
  effects.
- `merged_unread_stands`: a passed task no read of whose own head stands, whose own pull request merged to main, is
  not returned, is not made done by the finish, and holds no task: it stands as on main (LEGION's decision of
  2026-12-16 22:42Z), whether or not a run of it stands.
-/

namespace Workflow

namespace UnreadRules

open Rows OwnHeadRead LackingRules

set_option linter.unusedSimpArgs false

/-! ## The case and its statement -/

/-- LEGION's decided case of 2026-12-17 06:33Z, of task `t` in state `s`: the plan attests and the tree does not linger,
`t` passed and implements, its needs are done (its read would be due), no read of its own current head stands, no run
of it at its place stands in the current generation (the runs `s` holds), and its own pull request did not merge to
main. -/
def UnreadCase (s : State) (t : Task) : Prop :=
  s.attests = true ∧ s.lingers = false ∧ t.state = TaskPassed ∧ implements t = true ∧ inputsDone s.tasks t = true ∧
    ownHeadCovered t = false ∧ (latestRunAt s.runs t.id t.«at»).2 = false ∧ onMainByOwnPullRequest t = false

instance (s : State) (t : Task) : Decidable (UnreadCase s t) := by unfold UnreadCase; infer_instance

/-- The statement over a settle pass `pass` (the copy's `returnLacking`, or a planted one): from every stepping whose
tasks keep the rows' contract, each task in the decided case is returned to its last implementation step, its count of
returns raised, entered there with its start owed or held: none is left waiting. -/
def ReturnsUnread (pass : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, Contract st.s → ∀ j < st.s.tasks.length, UnreadCase st.s (st.s.tasks.getD j default) →
    ReturnedBy st (pass st) (st.s.tasks.getD j default) ((pass st).s.tasks.getD j default)

/-- The copy's pass names each task of the decided case. -/
theorem returnsLacking_of_unreadCase {s : State} {t : Task} (h : UnreadCase s t) : returnsLacking s t = true := by
  obtain ⟨ha, hl, hp, hi, hd, ho, hr, hm⟩ := h
  unfold returnsLacking unreadable
  simp [ha, hl, hp, hi, hd, ho, hr, hm]

/-- The copy's settle returns each passed task it cannot read. -/
theorem unread_returns : ReturnsUnread returnLacking := fun st hc j hj hu =>
  ((returnLacking_spec st hc).2.1 j hj).1 (returnsLacking_of_unreadCase hu)

/-! ## Every other case is as it was -/

/-- The case of the pass before the decision (the copy at 953bf344): the plan attests, the tree does not linger, the
task's own head's read stands and lacks an input, its own pull request did not merge to main, and it passed or waits
for attestation at the merge's gate (LEGION's decisions of 2026-12-16 22:36Z and 22:53Z; "to main", the spec's v105). -/
def lackingCase (s : State) (t : Task) : Bool :=
  s.attests && !s.lingers && readLacksInput s t && !onMainByOwnPullRequest t &&
    (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t)

/-- The case the decision adds, as the copy reads it. -/
def unreadCase (s : State) (t : Task) : Bool :=
  s.attests && !s.lingers && unreadable s t && !onMainByOwnPullRequest t && t.state == TaskPassed

/-- The settle's last pass before the decision: the copy's `returnLacking` at 953bf344, whose case is `lackingCase`. -/
def lackingPass (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let s0 := st.s
  let mut st := st
  for t in s0.tasks do
    let u := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
    if lackingCase s0 t && lastImplementation u != 0 then
      st := returnInput st t.id (lastImplementation u) (lackingWhy t u) default
  return st

/-- The pass's cases are the case before the decision and the decided case. -/
theorem returnsLacking_iff (s : State) (t : Task) : returnsLacking s t = (lackingCase s t || unreadCase s t) := by
  unfold returnsLacking lackingCase unreadCase
  generalize s.attests = a
  generalize s.lingers = l
  generalize readLacksInput s t = r
  generalize unreadable s t = u
  generalize onMainByOwnPullRequest t = m
  generalize (t.state == TaskPassed) = p
  generalize (t.state == TaskRunning && t.wait == WaitAttestation && merges t) = g
  revert a l r u m p g
  decide

/-- No task is in both cases: a read of its own current head stands in the first and not in the second. -/
theorem cases_disjoint (s : State) (t : Task) : (lackingCase s t && unreadCase s t) = false := by
  unfold lackingCase unreadCase readLacksInput unreadable
  cases ownHeadCovered t <;> simp

/-- A loop whose bodies agree on the list's elements gives the same answer. -/
theorem forIn_congr_mem {α β : Type} (l : List α) (init : β) {f g : α → β → Id (ForInStep β)}
    (h : ∀ a ∈ l, ∀ b, f a b = g a b) : forIn l init f = forIn l init g := by
  induction l generalizing init with
  | nil => rfl
  | cons x xs ih =>
    rw [List.forIn_cons, List.forIn_cons, h x List.mem_cons_self init]
    have hrest : ∀ b, forIn xs b f = forIn xs b g := fun b =>
      ih b fun a ha => h a (List.mem_cons_of_mem _ ha)
    simp only [hrest]

/-- From every stepping no task of which is in the decided case, the settle's last pass is the pass before the
decision: the same state and the same effects. -/
theorem returnLacking_frame (st : Stepping) (h : ∀ t ∈ st.s.tasks, unreadCase st.s t = false) :
    returnLacking st = lackingPass st := by
  rw [returnLacking_eq]
  unfold lackingPass
  simp only [Id.run_bind, Id.run_pure]
  split
  · rfl
  · refine congrArg Id.run (forIn_congr_mem _ _ fun t ht p => ?_)
    unfold lackingStep
    rw [returnsLacking_iff, h t ht, Bool.or_false]
    split
    · rw [← returnInput_moved]
    · rfl

/-! ## A task whose own pull request merged to main -/

/-- A passed task no read of whose own current head stands and whose own pull request merged to main: the settle's
last pass does not return it, the finish does not make it done, and it holds no task, as it counts as done for every
task that needs it and for the merge's gate (`inputDone`): it stands as on main (LEGION's decision of 2026-12-16
22:42Z), whether or not a run of it stands in the current generation. -/
theorem merged_unread_stands (st : Stepping) (hc : Contract st.s) (j : Nat) (hj : j < st.s.tasks.length)
    (hp : (st.s.tasks.getD j default).state = TaskPassed)
    (hm : onMainByOwnPullRequest (st.s.tasks.getD j default) = true)
    (ho : ownHeadCovered (st.s.tasks.getD j default) = false) :
    (returnLacking st).s.tasks.getD j default = st.s.tasks.getD j default ∧
    ((finishAttested st).s.tasks.getD j default).state ≠ TaskDone ∧
    inputDone (st.s.tasks.getD j default) = true ∧
    ∀ u, inputsDone (st.s.tasks.set j { st.s.tasks.getD j default with state := TaskDone }) u =
      inputsDone st.s.tasks u := by
  have hr : returnsLacking st.s (st.s.tasks.getD j default) = false := by
    unfold returnsLacking
    rw [hm]
    simp
  have hs : standsOnMain (st.s.tasks.getD j default) = true := by
    unfold standsOnMain stepsPassed
    rw [hp, hm]
    simp
  have hnd : ((finishAttested st).s.tasks.getD j default).state ≠ TaskDone := by
    intro hd
    obtain ⟨h1, h2, -⟩ := finishAttested_reads_own_head st j hd (by rw [hp]; decide)
    obtain ⟨-, -, hf⟩ := finishAttested_keeps_read st
    obtain ⟨f1, -, f3, f4⟩ := hf j
    have hcov : ownHeadCovered (st.s.tasks.getD j default) = true := by
      unfold ownKey at h2
      rw [f1, f3, f4] at h2
      rw [f3] at h1
      unfold ownHeadCovered
      generalize st.s.tasks.getD j default = T at h1 h2
      simp [h1, h2]
    rw [ho] at hcov
    exact absurd hcov (by decide)
  exact ⟨((returnLacking_spec st hc).2.1 j hj).2 hr, hnd, inputDone_of_standsOnMain hs,
    fun u => inputsDone_holds_no_dependent st.s.tasks j u hj hs⟩

/-- info: 'Workflow.UnreadRules.unread_returns' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unread_returns
/-- info: 'Workflow.UnreadRules.returnsLacking_iff' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnsLacking_iff
/-- info: 'Workflow.UnreadRules.cases_disjoint' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cases_disjoint
/-- info: 'Workflow.UnreadRules.returnLacking_frame' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms returnLacking_frame
/-- info: 'Workflow.UnreadRules.merged_unread_stands' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged_unread_stands

end UnreadRules

end Workflow
