import Cores.Workflow.Rows.Frame
import Cores.Workflow.ProofsBase
import Cores.Workflow.Witnesses.SeveralMerges

/-!
# The take of a merge with several merging tasks (LEGION's rule of 2026-12-17 23:11Z; R12, R22)

"A merge ends its task, not the issue. The issue goes to verifying only when each merging task has merged." The copy's
`takeMerge` writes the task it takes verifying, the issue's move into verifying, where every other merging task has
merged (`othersMerged`), and done otherwise; the `take_merge` it emits names the task and the task's own pull request.

- `take_state`: the task a take writes, as `takeMerge` writes it.
- `take_verifies_iff`: a take of a merging task writes it verifying exactly where every other merging task of the
  stepping has merged (done or verifying), and done otherwise.
- `take_effect`: the take's last effect is the `take_merge` of the task, by its own pull request's repository and
  number.
- `FirstMergeVerifies` (the fault): today's single-merge take, which writes every taken task verifying, refuted by
  `take_verifies_iff` on the two-merge witness (`refutes`), with its control (`control`).
-/

namespace Workflow.SeveralMergesRules

open Workflow

/-- The task a take writes. -/
theorem take_state (st : Stepping) (t : Task) (step : LineStep) (claim : String) (ended : Notice) :
    (takeMerge st t step claim ended).s.tasks =
      putTask st.s.tasks (taskIndex st.s.tasks t.id).1
        { t with state := if othersMerged st.s.tasks t then TaskVerifying else TaskDone } :=
  Rows.takeMerge_tasks st t step claim ended

/-- Every other merging task has merged. -/
def OthersMerged (tasks : List Task) (t : Task) : Prop :=
  ∀ u ∈ tasks, u.id ≠ t.id → merges u = true → isDone u = true

theorem othersMerged_iff (tasks : List Task) (t : Task) (hm : merges t = true) :
    othersMerged tasks t = true ↔ OthersMerged tasks t := by
  unfold othersMerged OthersMerged
  simp only [hm, Bool.not_true, Bool.false_or, List.all_eq_true, Bool.or_eq_true, beq_iff_eq, Bool.not_eq_true']
  constructor
  · intro h u hu hne hmu
    rcases h u hu with (h1 | h1) | h1
    · exact absurd h1 hne
    · rw [hmu] at h1; exact absurd h1 (by decide)
    · exact h1
  · intro h u hu
    by_cases hne : u.id = t.id
    · exact Or.inl (Or.inl hne)
    · cases hmu : merges u
      · exact Or.inl (Or.inr rfl)
      · exact Or.inr (h u hu hne hmu)

/-- A take of a merging task writes it verifying, the issue's move into verifying, exactly where every other merging
task has merged, and done otherwise. -/
theorem take_verifies_iff (tasks : List Task) (t : Task) (hm : merges t = true) :
    (if othersMerged tasks t then TaskVerifying else TaskDone) = TaskVerifying ↔ OthersMerged tasks t := by
  rw [← othersMerged_iff tasks t hm]
  cases othersMerged tasks t <;> decide

/-- An emitted effect stands among the stepping's effects, by the next id. -/
theorem emit_mem (st : Stepping) (e : Effect) : { e with id := st.s.lastEffect + 1 } ∈ (emit st e).2.effects := by
  rw [emit_eq]
  exact List.mem_append_right _ (List.mem_singleton_self _)

/-- The take's `take_merge` names the task and its own pull request. -/
theorem take_effect (st : Stepping) (t : Task) (step : LineStep) (claim : String) (ended : Notice) :
    ∃ f ∈ (takeMerge st t step claim ended).effects, f.kind = EffectTakeMerge ∧ f.step.task = t.id ∧
      f.merge = { repo := t.pullRepo, number := t.pullNumber } := by
  unfold takeMerge
  simp only [Id.run_pure]
  exact ⟨_, emit_mem _ _, rfl, rfl, rfl⟩

/-! ## The fault: the first merge verifies the issue -/

/-- Today's single-merge take: every taken task is written verifying. -/
def oldTakeState (_ : List Task) (_ : Task) : String := TaskVerifying

/-- The two-merge witness's tasks before its first take: `a` and `b` merge, `a`'s own pull request merged. -/
def firstTasks : List Task := (Witnesses.SeveralMerges.twoRunning PullRequestMerged PullRequestOpen).tasks

/-- The statement over a take rule `rule`: on the two-merge witness's first take, of `a`, the taken task is verifying
only where every other merging task has merged. -/
def TakeVerifiesOnlyLast (rule : List Task → Task → String) : Prop :=
  rule firstTasks (firstTasks.getD 0 default) = TaskVerifying → OthersMerged firstTasks (firstTasks.getD 0 default)

theorem holds : TakeVerifiesOnlyLast fun ts t => if othersMerged ts t then TaskVerifying else TaskDone :=
  fun h => (take_verifies_iff firstTasks _ (by decide)).1 h

theorem refutes : ¬ TakeVerifiesOnlyLast oldTakeState := by
  intro h
  have hb := h rfl (firstTasks.getD 1 default) (by decide) (by decide) (by decide)
  exact absurd hb (by decide)

/-- The control: on that witness, `b` merges and has not merged, so the old take's verifying `a` is the issue's move
into verifying with `b` unmerged; the copy's take writes `a` done (`Witnesses.SeveralMerges.first_merge_ends_its_task`). -/
theorem control :
    merges ((Witnesses.SeveralMerges.twoRunning PullRequestMerged PullRequestOpen).tasks.getD 1 default) = true ∧
      isDone ((Witnesses.SeveralMerges.twoRunning PullRequestMerged PullRequestOpen).tasks.getD 1 default) = false ∧
      (taskOf Witnesses.SeveralMerges.firstOut.1.tasks "a").1.state = TaskDone := by
  decide +kernel

/-- info: 'Workflow.SeveralMergesRules.take_verifies_iff' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms take_verifies_iff

end Workflow.SeveralMergesRules
