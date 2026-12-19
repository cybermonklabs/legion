import Cores.Workflow.ProgressPassedNoMerge
import Cores.Workflow.ProgressHeads
import Cores.Workflow.ProgressClose

/-!
# A merge whose merger reported stands on a recorded pull request (`PullKept`, INFRA-6532)

`PullKept s`: the issue's own pull request has a state the record writes (`PullDomain`); each merge step of a line is
the merger's (`MergeRoles`) and each open run of the generation at a merge step is the merger's (`RunRoles`), both read
by the loader (`plan.RunsAs`, `plan/plan.go:554-561`; the run's role is its step's, `record.StartRun`); the rows are in
key order (`Heads.RowsSorted`); and a task that runs at its merge whose merger's row is completed stands on a recorded
pull request (`MergerKept`).

Every fact keeps it. The core completes the merger's row at a task's merge only through the merger's current report,
which rule 16a refuses while the record holds no pull request (`Step.lean`, `MERGE_NO_PULL_REQUEST`, LEGION
2026-12-18 23:26Z), and a task comes to run at its merge only through an entry, which writes the step's row afresh
(`enteredRow`, `engineEnter`, `clearHandoff`). Among the engine's writes, GitHub's keeps the own pull request of a task
at its merge recorded (`GitHubKeepsOwn`, LEGION 2026-12-19 05:29:34Z), and the generation clear resets the rows'
completion (`ClearedRows`, LEGION 2026-12-19 09:35:20Z).

The corollary (`noMergeAtClosedPull_of_pullKept`): a state that keeps `PullKept` holds no merge at rest on a pull request
the record does not hold, the configuration the close's exclusion `MergeAtClosedPull` named.
-/

namespace Workflow
namespace Progress

/-- A task that runs at its merge, whose merger's row at that place is completed. -/
def MergerDone (s : State) (t : Task) : Prop :=
  t.state = TaskRunning ∧ phaseAt t = Merging ∧ (rowAt s.rows t.id t.«at» Merger).completed ≠ 0

instance (s : State) (t : Task) : Decidable (MergerDone s t) := by unfold MergerDone; infer_instance

/-- The issue's own pull request has a state the record writes (`record.PullRequestState`,
`record/record_pull_request.go:420-426`), or none. -/
def PullDomain (s : State) : Prop :=
  s.pullRequest.state = "" ∨ s.pullRequest.state = PullRequestOpen ∨ s.pullRequest.state = PullRequestMerged ∨
    s.pullRequest.state = PullRequestClosed

instance (s : State) : Decidable (PullDomain s) := by unfold PullDomain; infer_instance

/-- Each merge step of a task's line is the merger's and attests nothing, and no line starts with its merge: the plan's
line is its steps, then the retro, then the merge (`plan.Line`, `plan/plan.go:657-675`; `corerun/workflowcore/line.go:
30-46`), each step run as its role (`plan.RunsAs`, `plan/plan.go:554-561`), an attesting step a tester's, a reviewer's or
one of a role not Legion's (`SelfCovStep.LoaderFrame`). -/
def MergeRoles (s : State) : Prop :=
  ∀ t ∈ s.tasks, (∀ st ∈ t.line, st.phase = Merging → st.role = Merger ∧ st.attests = false) ∧
    (t.line.getD 0 default).phase ≠ Merging

instance (s : State) : Decidable (MergeRoles s) := by unfold MergeRoles; infer_instance

/-- Each open run of the generation at a merge step of its task is the merger's: the engine opens a run for the owed
step's role (`record.StartRun`, `record/step_starts.go:561-630`, at the step `plan.RunsAs` gives the role). -/
def RunRoles (s : State) : Prop :=
  ∀ r ∈ s.openRuns, r.generation = s.generation → ∀ t ∈ s.tasks, t.id = r.task → (stepAt t r.place).1.phase = Merging →
    r.role = Merger

instance (s : State) : Decidable (RunRoles s) := by unfold RunRoles; infer_instance

/-- A task that runs at its merge whose merger reported stands on a recorded pull request. -/
def MergerKept (s : State) : Prop := ∀ t ∈ s.tasks, MergerDone s t → s.pullRequest.state ≠ ""

instance (s : State) : Decidable (MergerKept s) := by unfold MergerKept; infer_instance

/-- **The invariant.** -/
structure PullKept (s : State) : Prop where
  domain : PullDomain s
  roles : MergeRoles s
  runs : RunRoles s
  sorted : Heads.RowsSorted s.rows
  merger : MergerKept s

instance (s : State) : Decidable (PullKept s) :=
  decidable_of_iff (PullDomain s ∧ MergeRoles s ∧ RunRoles s ∧ Heads.RowsSorted s.rows ∧ MergerKept s)
    ⟨fun ⟨a, b, c, d, e⟩ => ⟨a, b, c, d, e⟩, fun ⟨a, b, c, d, e⟩ => ⟨a, b, c, d, e⟩⟩

/-- **A state that keeps `PullKept` holds no merge at rest on a pull request the record does not hold**: the open run
whose report was taken at the merge is the merger's (`RunRoles`), so its row is the merger's, which `MergerKept` reads;
the pull request is recorded, so open, merged or closed (`PullDomain`). -/
theorem noMergeAtClosedPull_of_pullKept {s : State} (h : PullKept s) : Close.NoMergeAtClosedPull s := by
  rintro t ht ⟨hidle, ⟨r, hr, hrt, hrp, hrg, hc, -⟩, hph, h1, h2, h3⟩
  have hrole : r.role = Merger := by
    refine h.runs r hr hrg t ht hrt.symm ?_
    rw [hrp]; exact hph
  rw [hrole] at hc
  have hne := h.merger t ht ⟨hidle.1, hph, hc⟩
  rcases h.domain with h0 | h0 | h0 | h0
  · exact hne h0
  · exact h1 h0
  · exact h2 h0
  · exact h3 h0

/-! ## A row of another key -/

theorem rowOf_filter_key (task : String) (p : Int64) (role : String) : ∀ rows : List Row,
    rowOf rows task p role = rowOf (rows.filter fun x => x.task == task && x.place == p && x.role == role) task p role
  | [] => rfl
  | x :: rows => by
    rw [rowOf_cons, List.filter_cons]
    by_cases hx : (x.task == task && x.place == p && x.role == role) = true
    · simp only [hx, ↓reduceIte, rowOf_cons]
    · simp only [hx, Bool.false_eq_true, ↓reduceIte]
      exact rowOf_filter_key task p role rows

theorem filter_putRow_key_ne {rows : List Row} {row : Row} {task : String} {p : Int64} {role : String}
    (h : ¬ (row.task = task ∧ row.place = p ∧ row.role = role)) :
    (putRow rows row).filter (fun x => x.task == task && x.place == p && x.role == role) =
      rows.filter (fun x => x.task == task && x.place == p && x.role == role) := by
  have hrow : (row.task == task && row.place == p && row.role == role) = false := by
    simp only [Bool.and_eq_false_iff, beq_eq_false_iff_ne]
    by_cases h1 : row.task = task
    · by_cases h2 : row.place = p
      · exact Or.inr fun h3 => h ⟨h1, h2, h3⟩
      · exact Or.inl (Or.inr h2)
    · exact Or.inl (Or.inl h1)
  unfold putRow put
  have hf := @binarySearchFunc_found _ _ _ rows row
    (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role))
  generalize binarySearchFunc rows row
    (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role)) = q at hf
  obtain ⟨i, found⟩ := q
  cases found
  · simp only [Bool.false_eq_true, ↓reduceIte, List.filter_append, List.filter_cons, hrow]
    rw [← List.filter_append, List.take_append_drop]
  · obtain ⟨hi, hc⟩ := hf rfl
    simp only [↓reduceIte]
    refine SettleAttest.filter_set_of_false
      (fun x : Row => x.task == task && x.place == p && x.role == role) hrow rows i fun hi' => ?_
    have hk := rowOrder_eq hc
    simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi', Option.getD_some] at hk
    rw [hk.1, hk.2.1, hk.2.2]
    exact hrow

/-- `putRow` leaves the row of every other key. -/
theorem rowAt_putRow_ne {rows : List Row} {row : Row} {task : String} {p : Int64} {role : String}
    (h : ¬ (row.task = task ∧ row.place = p ∧ row.role = role)) :
    rowAt (putRow rows row) task p role = rowAt rows task p role := by
  unfold rowAt
  rw [rowOf_filter_key, filter_putRow_key_ne h, ← rowOf_filter_key]

end Progress
end Workflow

/-- info: 'Workflow.Progress.noMergeAtClosedPull_of_pullKept' depends on axioms: [propext] -/
#guard_msgs in #print axioms Workflow.Progress.noMergeAtClosedPull_of_pullKept
