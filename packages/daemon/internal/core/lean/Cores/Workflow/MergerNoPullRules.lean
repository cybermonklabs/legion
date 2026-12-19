import Cores.Workflow.Proofs

/-!
# MergerNoPullRules: a merger's report of a merge the record holds no pull request of is refused (rule 16a)

LEGION's ruling of 2026-12-18 23:26Z (INFRA-6532), on ProgressProof's `cx_mergeAtClosedPull` (`infra-6532/progress`
b66fed97, `ProgressCloseCx.lean:276`), a stall SHARED by #10082 0d2156a2 and main 6ad3bb3e: a merger's report while the
record holds no pull request for the merging task is refused, MERGE_NO_PULL_REQUEST, its key unspent, and the task stays
owed to its merger, who can open or name the pull request and report again. It is no return to the implementer, which
would redo finished work.

"The record holds no pull request for the merging task" is the state's pull request with no state: the core's loader
fills `State.pullRequest` from the pull request row of the report's task and leaves it empty where there is none
(`corerun/workflowcore/load.go:323-330` at 0d2156a2), and the copy reads a pull request as held where its state is not
empty (`Step.lean`'s `stuckRound`). A row's state is open, merged or closed (`record.PullRequestState`,
`record/record_pull_request.go:424-426`), so the empty state is exactly ProgressProof's `MergeAtClosedPull` case
(neither open, nor merged, nor closed).

- `MergeNoPull`: rule 16a's case. Rules 1 to 16 pass the report (`Judged`, rule 9a's join wait, not lingering, no
  return, fence, attestation, body or rating refusal), and `NoPullMerge` holds: the report is current, the task stands
  at its merge, the role is the merger, and the state's pull request has no state. Rule 9a (LEGION 2026-12-19
  18:27:35Z) comes first: a merge task that waits for its join is refused HANDOFF_JOIN_WAITING
  (`JoinWaitingRules.join_waiting_refused`), so `MergeNoPull` excludes exactly that case.
- `merger_no_pull_refused`: `report` refuses it 409 MERGE_NO_PULL_REQUEST and changes nothing but the effect allocator
  (`Refused`): the key unspent, and the rows, runs, open runs, owed tasks, tasks and MergerOwed as they were.
- `ReportOwed`: ProgressProof's next move M3 (`Progress.lean:66` at b66fed97), the run of the task's step at its place
  open in the generation and its row not completed. `merger_report_stays_owed`: where the merger's report was owed, it
  still is after the refusal, so the merge task keeps its owed merger, and that next move.
- `MergerNoPullRefused stepFn`: the rule over a step function at every event of kind `Report`;
  `merger_no_pull_refused_step` proves it of the copy's `step`. `Faults/MergeAtClosedPull.lean` replays ProgressProof's
  state, plants today's taken report and refutes it.
-/

namespace Workflow.MergerNoPullRules

open Workflow

section Cases

variable (s : State) (r : Report)

/-- Rule 16a's case: rules 1 to 16 pass the report (`Judged`, then rules 9a and 11 to 16), and `NoPullMerge`. -/
def MergeNoPull : Prop :=
  Judged s r ∧ ¬ JoinWaiting s r ∧ s.lingers = false ∧ ¬ ReturnRefused s r ∧ ¬ ForwardFenced s r ∧
    ¬ AttestationRefused s r ∧ ¬ BodyMismatch s r ∧ ¬ RatingMismatch s r ∧ NoPullMerge s r

instance : Decidable (MergeNoPull s r) := by unfold MergeNoPull; infer_instance

end Cases

/-- ProgressProof's M3 (`Progress.lean:66` at b66fed97, `ReportOwed` there, read here without its case of a step whose
taken report always moves its task): the run of `t`'s step at `t`'s place is open in the generation, and the row of
that place and the run's role is not completed, so the run's report is owed. -/
def ReportOwed (s : State) (t : Task) : Prop :=
  ∃ o ∈ s.openRuns, o.task = t.id ∧ o.place = t.«at» ∧ o.generation = s.generation ∧
    (rowAt s.rows t.id t.«at» o.role).completed = 0

instance (s : State) (t : Task) : Decidable (ReportOwed s t) := by unfold ReportOwed; infer_instance

/-- **Rule 16a.** A merger's report of a merge the record holds no pull request of, which rules 1 to 16 pass, is
refused 409 MERGE_NO_PULL_REQUEST, and nothing but the effect allocator changes: the key is unspent, so the same report
is judged again, and the rows, runs, open runs, owed tasks, tasks and MergerOwed are as they were. -/
theorem merger_no_pull_refused {s : State} {t : Core.Time} {r : Report} (h : MergeNoPull s r) :
    Refused s 409 "MERGE_NO_PULL_REQUEST" (report s t r) ∧ (report s t r).1.applied = s.applied ∧
      (report s t r).1.rows = s.rows ∧ (report s t r).1.runs = s.runs ∧ (report s t r).1.openRuns = s.openRuns ∧
      (report s t r).1.owed = s.owed ∧ (report s t r).1.tasks = s.tasks ∧
      (report s t r).1.mergerOwed = s.mergerOwed := by
  obtain ⟨hJ, hjw, hl, hRet, hF, hAt, hB, hRat, hN⟩ := h
  rw [report_noPull hJ hjw hl hRet hF hAt hB hRat hN]
  exact ⟨refused_refuse s t _ _ _, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- **The merge task keeps its owed merger.** Where a task's report is owed (M3) before rule 16a refuses a report, it
is owed after: the refusal keeps the open runs, the rows, the tasks and the generation. -/
theorem merger_report_stays_owed {s : State} {t : Core.Time} {r : Report} (h : MergeNoPull s r) {T : Task}
    (ho : ReportOwed s T) : ReportOwed (report s t r).1 T := by
  obtain ⟨⟨h1, -⟩, -⟩ := merger_no_pull_refused (t := t) h
  rw [h1]
  exact ho

/-- Rule 16a over a step function: its answer to every event of kind `Report` in rule 16a's case is the refusal 409
MERGE_NO_PULL_REQUEST that changes nothing but the effect allocator. -/
def MergerNoPullRefused (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event), e.kind = EventReport → MergeNoPull s e.report →
    Refused s 409 "MERGE_NO_PULL_REQUEST" (stepFn s e)

/-- The copy's `step` meets rule 16a. -/
theorem merger_no_pull_refused_step : MergerNoPullRefused step := by
  intro s e he h
  have hs : step s e = report s e.«at» e.report := by
    simp only [step, he, beq_self_eq_true, ↓reduceIte]
  rw [hs]
  exact (merger_no_pull_refused h).1

/-- info: 'Workflow.MergerNoPullRules.merger_no_pull_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merger_no_pull_refused
/-- info: 'Workflow.MergerNoPullRules.merger_report_stays_owed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merger_report_stays_owed
/-- info: 'Workflow.MergerNoPullRules.merger_no_pull_refused_step' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merger_no_pull_refused_step

end Workflow.MergerNoPullRules
