import Cores.ProgressLine.Workflow.ProgressPassedNoMerge
import Cores.ProgressLine.Workflow.ProgressClose
import Cores.ProgressLine.Workflow.ProgressHeads

namespace ProgressLine
open _root_.Workflow

/-!
# A merge whose merger reported stands on a recorded pull request (`PullKept`, INFRA-6532)

`PullKept s`:

- `domain` (`PullDomain`): the issue's own pull request has a state the record writes, or none;
- `roles` (`MergeRoles`): each merge step of a line is the merger's and attests nothing, and no line starts with its
  merge (`plan.Line`, `plan/plan.go:657-675`; `plan.RunsAs`, `plan.go:554-561`);
- `runs` (`RunRoles`): each open run of the generation at a merge step of its task is the merger's (the loader reads
  an open run's role as its record names it, the role of its step, `record.StartRun`, `record/step_starts.go:547-555`,
  and its place as its kind's, `openRunOf`, `corerun/workflowcore/settle_inputs.go:57-73`);
- `merger` (`MergerKept`): a task that runs at its merge whose merger's row is completed stands on a recorded pull
  request;
- `sorted`: the rows in key order (`Heads.RowsSorted`, `load.go:439-441`).

What a fact reads besides (the loader's and the events' contracts, `FactLoads.pulls` and `closePulls`): at each
report, the row it reads through its role's entry run, at a role its task's line gives no place, is of its task
(`ReportOwnRun`); each own pull request event's pull request has a state the record writes (`PullRecorded`); after
each engine write, the pull request's state is one the record writes, the merge steps are the merger's and the open
runs at a merge step the merger's (`PullLoaded`).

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

/-- Each merge step of a task's line is the merger's and attests nothing, no line starts with its merge, and a line is
shorter than `2 ^ 62` steps: the plan's line is its steps, then the retro, then the merge (`plan.Line`,
`plan/plan.go:657-675`; `corerun/workflowcore/line.go:30-46`), each step run as its role (`plan.RunsAs`,
`plan/plan.go:554-561`), the merge attests nothing (`SelfCovStep.LoaderFrame`), and the plan's steps are few (the bound
`Heads.Shape` reads). -/
def MergeRoles (s : State) : Prop :=
  ∀ t ∈ s.tasks, (∀ st ∈ t.line, st.phase = Merging → st.role = Merger ∧ st.attests = false) ∧
    (t.line.getD 0 default).phase ≠ Merging ∧ t.line.length < 2 ^ 62

instance (s : State) : Decidable (MergeRoles s) := by unfold MergeRoles; infer_instance

/-- Each open run of the generation at a merge step of its task is the merger's. -/
def RunRoles (s : State) : Prop :=
  ∀ r ∈ s.openRuns, r.generation = s.generation → ∀ t ∈ s.tasks, t.id = r.task →
    (stepAt t r.place).1.phase = Merging → r.role = Merger

instance (s : State) : Decidable (RunRoles s) := by unfold RunRoles; infer_instance

/-- A task that runs at its merge whose merger reported stands on a recorded pull request. -/
def MergerKept (s : State) : Prop := ∀ t ∈ s.tasks, MergerDone s t → s.pullRequest.state ≠ ""

instance (s : State) : Decidable (MergerKept s) := by unfold MergerKept; infer_instance

/-- **The invariant.** -/
structure PullKept (s : State) : Prop where
  domain : PullDomain s
  roles : MergeRoles s
  runs : RunRoles s
  merger : MergerKept s
  sorted : Heads.RowsSorted s.rows

instance (s : State) : Decidable (PullKept s) :=
  decidable_of_iff (PullDomain s ∧ MergeRoles s ∧ RunRoles s ∧ MergerKept s ∧ Heads.RowsSorted s.rows)
    ⟨fun ⟨a, b, c, d, e⟩ => ⟨a, b, c, d, e⟩, fun ⟨a, b, c, d, e⟩ => ⟨a, b, c, d, e⟩⟩

/-- A report's row, read through its role's entry run at a role its task's line gives no place, is of its task: a
completion's task is its claim's run's task (`api/handoff.go:577`, `Task: position.task`, the position of the claim's
own run, `api/handoff_position.go:290-336`); the core reads the role's entry run there only for a role its task gives
no place (`core/workflow/step.go:119-122`, the copy's `report`, `Step.lean:704-707`). Go test:
`TestACompletionIsScopedToItsClaimsRun`. -/
def ReportOwnRun (s : State) (r : Report) : Prop :=
  rolePlace (Case.task s r) r.role = 0 → (roleEntryRun s.runs r.role).2 = true →
    (roleEntryRun s.runs r.role).1.task = (Case.task s r).id

instance (s : State) (r : Report) : Decidable (ReportOwnRun s r) := by unfold ReportOwnRun; infer_instance

/-- An own pull request event's pull request has a state the record writes: the event carries the record's row
(`Events.PullRequest`, `corerun/workflowcore/events.go:43-49`; `pullRequestOf`, `load.go:641-642`), whose state is a
`record.PullRequestState` (`record/record_pull_request.go:420-426`). -/
def PullRecorded (p : PullRequestEvent) : Prop :=
  p.own = true → p.pullRequest.state = PullRequestOpen ∨ p.pullRequest.state = PullRequestMerged ∨
    p.pullRequest.state = PullRequestClosed

instance (p : PullRequestEvent) : Decidable (PullRecorded p) := by unfold PullRecorded; infer_instance

/-- What the loader reads of each state an engine write leaves: its pull request's state, its lines' merges, its open
runs' roles (each as the record holds it: `record.PullRequestState`; `plan.RunsAs`, `plan/plan.go:554-561`, the
loader contract `Heads.Shape` reads too; the open run's stored role, `record.StartRun`, `record/step_starts.go:547-555`,
read by `openRunOf`, `corerun/workflowcore/settle_inputs.go:57-73`). -/
def PullLoaded (s : State) : Prop := PullDomain s ∧ MergeRoles s ∧ RunRoles s

instance (s : State) : Decidable (PullLoaded s) := by unfold PullLoaded; infer_instance

/-- The loads `PullKept` reads of a list of acts, from the state `s` it is applied to: each report's `ReportOwnRun`,
each pull request event's `PullRecorded`, each write's `PullLoaded`. -/
def ActsPullOf (stepFn : State → Event → State × List Effect) : State → List Act → Prop
  | _, [] => True
  | s, .event e :: acts => (e.kind = EventReport → ReportOwnRun s e.report) ∧
      (e.kind = EventPullRequest → PullRecorded e.pullRequest) ∧ ActsPullOf stepFn (stepFn s e).1 acts
  | _, .write s' :: acts => PullLoaded s' ∧ ActsPullOf stepFn s' acts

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

/-! ## Rows -/

/-- The row `rowOf` reads is the first of the rows of its key. -/
theorem rowOf_filter_key (task : String) (p : Int64) (role : String) : ∀ rows : List Row,
    rowOf rows task p role = rowOf (rows.filter fun x => x.task == task && x.place == p && x.role == role) task p role
  | [] => rfl
  | x :: rows => by
    rw [rowOf_cons, List.filter_cons]
    by_cases hx : (x.task == task && x.place == p && x.role == role) = true
    · simp only [hx, ↓reduceIte, rowOf_cons]
    · simp only [hx, Bool.false_eq_true, ↓reduceIte]
      exact rowOf_filter_key task p role rows

/-- `putRow` leaves the rows of every other key. -/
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

/-- The row `rowAt` reads of rows that start with a row of its key: that row. -/
theorem rowAt_cons_key {x : Row} {l : List Row} {task : String} {p : Int64} {role : String}
    (hx : (x.task == task && x.place == p && x.role == role) = true) : rowAt (x :: l) task p role = x := by
  unfold rowAt
  rw [rowOf_cons]
  simp only [hx, ↓reduceIte]

/-- The rows of a key in a list put: the rows of that key before the put position, then the written row where it has
that key, then those after; where the put replaces a row, the replaced one has the written row's key. -/
theorem rowAt_putRow_cases (rows : List Row) (w : Row) (task : String) (p : Int64) (role : String) :
    rowAt (putRow rows w) task p role = w ∨ rowAt (putRow rows w) task p role = rowAt rows task p role := by
  by_cases hk : w.task = task ∧ w.place = p ∧ w.role = role
  · obtain ⟨h1, h2, h3⟩ := hk
    subst h1 h2 h3
    let P : Row → Bool := fun x => x.task == w.task && x.place == w.place && x.role == w.role
    have hPw : P w = true := by simp [P]
    have hfilt : ∀ l : List Row, rowAt l w.task w.place w.role = rowAt (l.filter P) w.task w.place w.role := by
      intro l
      unfold rowAt
      rw [rowOf_filter_key]
    rw [hfilt (putRow rows w), hfilt rows]
    unfold putRow put
    have hf := @binarySearchFunc_found _ _ _ rows w
      (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role))
    generalize binarySearchFunc rows w
      (fun x y => (compare x.task y.task).then <| (compare x.place y.place).then (compare x.role y.role)) = q at hf
    obtain ⟨i, found⟩ := q
    cases found
    · simp only [Bool.false_eq_true, ↓reduceIte]
      have hsplit : rows.filter P = (rows.take i).filter P ++ (rows.drop i).filter P := by
        rw [← List.filter_append, List.take_append_drop]
      rw [List.filter_append, List.filter_cons, hPw, hsplit]
      simp only [↓reduceIte]
      rcases hT : (rows.take i).filter P with _ | ⟨x, xs⟩
      · left; exact rowAt_cons_key hPw
      · right
        have hx : P x = true := (List.mem_filter.1 (hT ▸ List.mem_cons_self : x ∈ (rows.take i).filter P)).2
        rw [List.cons_append, List.cons_append, rowAt_cons_key hx, rowAt_cons_key hx]
    · obtain ⟨hi, hc⟩ := hf rfl
      simp only [↓reduceIte]
      have hk := rowOrder_eq hc
      have hPi : P (rows[i]'hi) = true := by
        simp only [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem hi, Option.getD_some] at hk
        simp [P, hk.1, hk.2.1, hk.2.2]
      have hset : rows.set i w = rows.take i ++ w :: rows.drop (i + 1) := by
        rw [List.set_eq_take_append_cons_drop, if_pos hi]
      have hR : rows.filter P = (rows.take i).filter P ++ (rows[i]'hi :: rows.drop (i + 1)).filter P := by
        rw [← List.filter_append, ← List.drop_eq_getElem_cons hi, List.take_append_drop]
      rw [hset, hR]
      rw [List.filter_append, List.filter_cons, List.filter_cons, hPw, hPi]
      simp only [↓reduceIte]
      rcases hT : (rows.take i).filter P with _ | ⟨x, xs⟩
      · left; exact rowAt_cons_key hPw
      · right
        have hx : P x = true := (List.mem_filter.1 (hT ▸ List.mem_cons_self : x ∈ (rows.take i).filter P)).2
        rw [List.cons_append, List.cons_append, rowAt_cons_key hx, rowAt_cons_key hx]
  · right
    unfold rowAt
    rw [rowOf_filter_key, filter_putRow_key_ne hk, ← rowOf_filter_key]

end Progress
end Workflow

/--
info: 'ProgressLine.Workflow.Progress.noMergeAtClosedPull_of_pullKept' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms _root_.ProgressLine.Workflow.Progress.noMergeAtClosedPull_of_pullKept

end ProgressLine
