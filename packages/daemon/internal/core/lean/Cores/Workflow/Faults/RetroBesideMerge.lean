import Cores.Workflow.ProgressFinal
import Cores.Workflow.RetroStart
import Cores.Workflow.Faults.ProgressReadmitOwes
import Cores.Workflow.Faults.ProgressPullCleared

/-!
# The retro beside the merge: a fact the registered writes admit and the old ones refuse (INFRA-6532)

RunStartCheck's finding (agreed by Main, 2026-12-20): Go starts a merging task's retro beside its merge at the task's
first move into merging (`startMove`, `workflow/engine_phase_start.go:180-184` → `giveRetroBesideMerge`,
`retro.go:428-452` → `openRetroOn`, `:282-300` → `record.StartRun`, `steps.go:369`): a run at place 0 on a line with no
retro (`corerun/workflowcore/line.go:72-95`; every run this release starts, `engine_phase_start.go:241`), in the role
`implementer`, entry 0, then opens that retro (`OpenRetroAfterClose`, `retro.go:315`). The copy's run start before this
change (`EngineWrite.startRun`) admits only a run at the place its task stands (its witness and `StartsStep`), so a fact
holding this start met no contract and the guarantee said nothing of it.

The fixture is `ProgressPullCleared.mergeOwedOpen` with the open pull request `m`'s own (`mergeOwnOpen`): task `m` runs
at its merge (place 2 of `[implementation, merge]`), its merger's run open, its own pull request open; it keeps `Inv`
and `KeptAll`. `mergeOwedOpen`'s pull request names no task, so Go's load for a report of `m` (`loadFor`) finds no
pull request of `m`, and every completion of its merger is refused 409 MERGE_NO_PULL_REQUEST (`NothingToMerge`, a
stated exclusion): the control needs the pull request to be `m`'s own. The fact: the retro's start (`started`,
`EngineWrite.retroStart`), then its opening (`opened`, `EngineWrite.retroOpens`), then the close.

- `acts_ok`, `acts_loads`: the fact meets the registered contract (`FactActs`) and its loads (`FactLoads`).
- `control`: the guarantee applied to it (`fact_keeps_progress_step`): the result keeps `Inv`, every open task has a
  next move, and the retro run is open at the close's end (`retroOpen` keeps it, `Step.lean:949`), read by no
  current-run reader (`unread`).
- `refutes`: under the old write set (`OldWrite`: the registered writes, each run it opens standing where its task
  stands, as the old run-start's witness made every run start, `startRun`, and as a carried run stands, `Carries`) the
  same fact fails the contract; `old_startRun_refuses`: the old run start's premises (`StartsStep`, the witness) are
  false of this run.
-/

namespace Workflow.Faults.RetroBesideMerge

open Workflow Workflow.Progress
open Workflow.Faults.ProgressReadmitOwes (ActsOKWith FactActsWith not_finishedAttesterUncovered)
open Workflow.Faults.ProgressPullCleared (mergeOwedOpen mergeTask)

/-- Unfold the parts of a statement that carry no `Decidable` instance, then decide. -/
local macro "kdecide" : tactic => `(tactic| (
  try unfold Rows.Contract
  try unfold Rows.ImplementsAtSteps
  try unfold OneMerge
  try unfold OwesApart
  try unfold EntriesBelow
  try unfold RunsApart
  try unfold NoHolds
  try unfold Ledger
  try unfold Occupants
  try unfold IdsPositive
  repeat' apply And.intro
  all_goals decide +kernel))

instance (s : State) (t : Task) : Decidable (Close.WorkUnstood s t) := by unfold Close.WorkUnstood; infer_instance
instance (s : State) : Decidable (Close.WorkNotStanding s) := by unfold Close.WorkNotStanding; infer_instance

/-- `mergeOwedOpen` with its open pull request `m`'s own. -/
def mergeOwnOpen : State :=
  { mergeOwedOpen with pullRequest := { mergeOwedOpen.pullRequest with task := "m" } }

theorem before_inv : Inv mergeOwnOpen := by
  repeat' apply And.intro
  all_goals first | exact ⟨fun _ => 0, by kdecide⟩ | kdecide

theorem before_keptAll : Progress.KeptAll mergeOwnOpen := by decide +kernel

/-- `m`'s retro run beside its merge: place 0, role `implementer`, entry 0, of the issue's generation, its retro not yet
open (`retro.go:300`, `RunEntry{}`). -/
def retroRun : OpenRun :=
  { (default : OpenRun) with generation := 3, task := "m", place := 0, role := Implementer, claim := "r", entry := 0 }

/-- The run the loader reads of that start. -/
def retroRunRow : Run :=
  { (default : Run) with task := "m", place := 0, role := Implementer, claim := "r", entry := 0 }

/-- The state the retro's start leaves (`EngineWrite.retroStart`). -/
def started : State := startWrite mergeOwnOpen retroRun retroRunRow mergeOwnOpen.rows

/-- The open runs with `m`'s retro opened (`OpenRetroAfterClose`, `retro.go:315`; the loader reads the retro open on
the retro's run alone, `settle_inputs.go:76-86`). -/
def openedRuns : List OpenRun :=
  started.openRuns.map fun o => if o.task == "m" && o.place == 0 then { o with retroOpen := true } else o

/-- The state the retro's opening leaves (`EngineWrite.retroOpens`). -/
def opened : State := { started with openRuns := openedRuns }

/-- The fact: the retro's start, then its opening; then the close. -/
def acts : List Act := [.write started, .write opened]

/-- The state the fact leaves. -/
def result : State := factOf step mergeOwnOpen acts 300 [] []

/-- The retro's start is the registered write `retroStart`: `m` merges, stands at its merge in the workflow, and the run
is at place 0 of the issue's generation. -/
theorem retro_write : EngineWrite mergeOwnOpen started [] [] :=
  EngineWrite.retroStart mergeOwnOpen retroRun retroRunRow rfl rfl rfl rfl rfl rfl rfl rfl
    ⟨mergeTask, List.mem_singleton_self _, rfl, by decide +kernel, Or.inl rfl, Or.inl ⟨rfl, rfl, by decide +kernel⟩⟩

/-- The retro's opening is the registered write `retroOpens`: only the retro's run flips, of generation 3. -/
theorem opened_write : EngineWrite started opened [] [] :=
  EngineWrite.retroOpens started 3 true openedRuns (by decide +kernel) (by decide +kernel)

/-- **The fact meets the registered contract** (`FactActs`). -/
theorem acts_ok : FactActs step 300 [] [] mergeOwnOpen [] acts := by
  refine ⟨trivial, [], [], retro_write, ?_, ?_, ?_, trivial, [], [], opened_write, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    rfl, trivial⟩
  all_goals (repeat' apply And.intro)
  all_goals first | exact ⟨fun _ => 0, by kdecide⟩ | kdecide

/-- The fact meets `FactActsN` (`FactActs` with the loader's frame after each write; no report). -/
theorem acts_okN : FactActsN step 300 [] [] mergeOwnOpen [] acts := by
  refine ⟨trivial, [], [], retro_write, ?_, ?_, ?_, ?_, trivial, [], [], opened_write, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_,
    rfl, trivial⟩
  all_goals (repeat' apply And.intro)
  all_goals first | exact ⟨fun _ => 0, by kdecide⟩ | kdecide

/-- **The fact's loads** (`FactLoads`): its acts as `FactActsN` admits them, the rows after each write sorted, the pull
request loaded, no act inside its close, its result's lines of the shape, and no report. -/
theorem acts_loads : Progress.FactLoads step mergeOwnOpen acts 300 [] [] :=
  ⟨acts_okN, ⟨by decide +kernel, by decide +kernel, trivial⟩, trivial, trivial, by decide +kernel,
    ⟨by decide +kernel, by decide +kernel, trivial⟩, trivial, trivial, by decide +kernel, by decide +kernel⟩

/-- **No current-run reader reads the retro run**: it stands at place 0, where no step is, and `m` at its merge
(`Retro.retroStart_unread`). -/
theorem unread :
    (¬ ∃ u ∈ mergeOwnOpen.tasks, u.id = retroRun.task ∧ u.«at» = retroRun.place) ∧ started.runs = mergeOwnOpen.runs ∧
      (∀ u ∈ mergeOwnOpen.tasks, (OpenRunAt started u ↔ OpenRunAt mergeOwnOpen u) ∧
        (ReportOwed started u ↔ ReportOwed mergeOwnOpen u)) :=
  Retro.retroStart_unread (by decide +kernel) rfl (List.mem_singleton_self _) rfl (by decide +kernel) (Or.inl rfl)

/-- **The control: the guarantee holds of the fact** (`fact_keeps_progress_step` applied): it meets the contract and
its loads, its result keeps `Inv`, holds none of the stated exclusions, and every open task of it has a next move,
wherever the notices it owes reach; the retro run stays open at the close's end. -/
theorem control (reaches : Notice → Prop) (hR : ∀ t n, NoticeOwed result t n → reaches n) :
    FactActs step 300 [] [] mergeOwnOpen [] acts ∧ { retroRun with retroOpen := true } ∈ result.openRuns ∧
      Inv result ∧ Close.StatedExcluded result ∧ Progressing reaches result := by
  have hX : Close.StatedExcluded result :=
    ⟨not_finishedAttesterUncovered (by decide +kernel), by decide +kernel, by decide +kernel, by decide +kernel,
      by decide +kernel, by decide +kernel, by decide +kernel⟩
  have h := fact_keeps_progress_step reaches mergeOwnOpen acts 300 [] [] before_inv before_keptAll acts_ok acts_loads
  exact ⟨acts_ok, by decide +kernel, h.1, hX, h.2 hX hR⟩

/-! ## The old write set -/

/-- Each run a write opens stands where its task stands: the old run start's witness (`EngineWrite.startRun`, "a task
of the plan standing at its place"), and a carried run's (`readmitCarried`, `newRun`: `Carries`, a running task at the
run's place). Before the retro's starts every write that opens a run opened it so. -/
def OpensAtTask (s s' : State) : Prop :=
  ∀ r ∈ s'.openRuns, r ∉ s.openRuns → ∃ t ∈ s.tasks, t.id = r.task ∧ t.«at» = r.place

/-- The old write set: the registered writes, each run it opens standing where its task stands (no retro start). -/
def OldWrite (s s' : State) (Q R : List (String × Int64)) : Prop := EngineWrite s s' Q R ∧ OpensAtTask s s'

/-- **The old write set refuses the fact**: the retro's start opens a run at place 0, where no task of
`mergeOwnOpen` stands (`m` stands at its merge, place 2). -/
theorem refutes : ¬ FactActsWith OldWrite Contract step 300 [] [] mergeOwnOpen [] acts := by
  simp only [FactActsWith]
  rintro ⟨-, Q, R, ⟨-, hopen⟩, -⟩
  obtain ⟨t, ht, -, hat⟩ := hopen retroRun (by decide +kernel) (by decide +kernel)
  have he : t = mergeTask := List.mem_singleton.1 ht
  subst he
  exact absurd hat (by decide +kernel)

/-- **The old run start's premises are false of the retro run**: no task of that id stands at place 0 (the witness), and
the step at place 0 runs no role (`StartsStep`: `stepAt t 0` is no step, `Retro.place_zero_no_step`). -/
theorem old_startRun_refuses :
    ¬ (∃ t ∈ mergeOwnOpen.tasks, t.id = retroRun.task ∧ t.«at» = retroRun.place ∧ t.state = TaskRunning ∧
      t.wait = "") ∧ ¬ StartsStep mergeOwnOpen retroRun := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/-- info: 'Workflow.Faults.RetroBesideMerge.retro_write' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retro_write
/-- info: 'Workflow.Faults.RetroBesideMerge.acts_ok' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts_ok
/-- info: 'Workflow.Faults.RetroBesideMerge.acts_loads' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms acts_loads
/-- info: 'Workflow.Faults.RetroBesideMerge.unread' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unread
/-- info: 'Workflow.Faults.RetroBesideMerge.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.RetroBesideMerge.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RetroBesideMerge.old_startRun_refuses' depends on axioms: [propext] -/
#guard_msgs in #print axioms old_startRun_refuses

end Workflow.Faults.RetroBesideMerge
