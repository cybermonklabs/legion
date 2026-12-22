import Cores.ProgressLine.Workflow.Progress
import Cores.ProgressLine.Workflow.C5Frames

namespace ProgressLine
open _root_.Workflow

/-!
# The retro's starts open a run no reader takes for a task's current run (INFRA-6532)

The engine opens a merging task's retro run away from the task's step (`EngineWrite.retroStart`, `retroRestart`,
`Fact.lean`): at place 0 on a line with no retro (`corerun/workflowcore/line.go:72-95`, the retro beside the merge,
`engine_phase_start.go:241`), or at the line's retro place, in the role `implementer`, entry 0 (a restart keeps the old
run's entry). Main's condition of 2026-12-20 (RunStartCheck's finding): the claim that nothing reads such a run as a
task's current run is proved here.

- `step_place_ge_one`, `place_zero_no_step`, `isStepPlace_ne_zero`: no step stands at place 0. The copy numbers a
  line's steps from 1 (`stepAt`, `Stepping.lean:140-142`: a place below 1 is no step; `isStepPlace`, `:144-146`), as
  Go does (`corerun/workflowcore/line.go`'s `place`: steps from 1, place 0 the task waiting for its needs,
  `line.go:191-224`).
- `merging_at_ne`, `retro_unstood`: a merging task stands at its merge, so not at place 0 or at its line's retro place;
  with distinct ids, no task stands at a retro run's place.
- `startWrite_runs`: an entry-0 run where no task stands leaves the generation's runs as they were: the loader reads an
  entry-0 run only at the place its task stands at (`t.At == read.Place`, `load.go:539-548`; `startWrite`).
- `openRunAt_retro`, `reportOwed_retro`: the copy's current-run readers, keyed by the task's id and the place it stands
  at (`OpenRunAt`, `Fact.lean`; `ReportOwed`, `Progress.lean`), read the same of every task after such a start as before.
- `retroStart_unread`, `retroRestart_unread`: for each retro write in the workflow (the merging task at its merge;
  a restart there at place 0, entry 0), no task stands at the run's place, the runs are kept, and the readers read
  nothing new.
- `progressing_of_out`, `retroStart_out_progressing`: `Progressing` asks nothing of an issue out of the workflow
  (`Progress.lean:272-273`), so a retro started after the issue's close (`retroStart`'s case (b), `linger.go:169, 202,
  401`) adds no move: the state it leaves is out of the workflow.
-/

namespace Workflow
namespace Progress
namespace Retro

/-- **No step stands at place 0** (`stepAt`, `Stepping.lean:140-142`). -/
theorem place_zero_no_step (t : Task) : stepAt t 0 = (default, false) := by
  unfold stepAt
  rfl

/-- **Every step place is at least 1**: `stepAt` finds a step only at a place not below 1. -/
theorem step_place_ge_one {t : Task} {p : Int64} (h : (stepAt t p).2 = true) : ¬ p < 1 := by
  unfold stepAt at h
  split at h
  · exact absurd h (by decide)
  · rename_i hc
    intro hp
    apply hc
    simp [hp]

/-- A step place is not 0. -/
theorem step_place_ne_zero {t : Task} {p : Int64} (h : (stepAt t p).2 = true) : p ≠ 0 := by
  intro hp
  subst hp
  rw [place_zero_no_step] at h
  exact absurd h (by decide)

/-- A place `isStepPlace` names is a step place, so not 0. -/
theorem isStepPlace_ne_zero {t : Task} {p : Int64} (h : isStepPlace t p = true) : p ≠ 0 := by
  intro hp
  subst hp
  unfold isStepPlace at h
  rw [place_zero_no_step] at h
  exact absurd h (by decide)

/-- **A merging task stands at its merge**, so not at place 0 (no step) nor at its line's retro place. -/
theorem merging_at_ne {t : Task} {p : Int64} (hph : phaseAt t = Merging)
    (hp : p = 0 ∨ (stepAt t p).1.phase = Retro) : t.«at» ≠ p := by
  intro he
  unfold phaseAt at hph
  rw [he] at hph
  rcases hp with rfl | hr
  · rw [place_zero_no_step] at hph
    exact absurd hph (by decide)
  · rw [hr] at hph
    exact absurd hph (by decide)

/-- **No task stands at a merging task's retro run's place**, with distinct ids: the only task of that id is at its
merge. -/
theorem retro_unstood {s : State} {r : OpenRun} (hN : (s.tasks.map (·.id)).Nodup) {t : Task} (ht : t ∈ s.tasks)
    (hid : t.id = r.task) (hph : phaseAt t = Merging) (hp : r.place = 0 ∨ (stepAt t r.place).1.phase = Retro) :
    ¬ ∃ u ∈ s.tasks, u.id = r.task ∧ u.«at» = r.place := by
  rintro ⟨u, hu, huid, hat⟩
  have he : u = t := C5Frames.eq_of_ids_nodup hN hu ht (huid.trans hid.symm)
  subst he
  exact merging_at_ne hph hp hat

/-- **An entry-0 run where no task stands keeps the generation's runs** (`startWrite`; the loader's entry-0 runs,
`load.go:539-548`). -/
theorem startWrite_runs {s : State} {r : OpenRun} {run : Run} {rows : List Row} (he : r.entry = 0)
    (hn : ¬ ∃ u ∈ s.tasks, u.id = r.task ∧ u.«at» = r.place) : (startWrite s r run rows).runs = s.runs := by
  show (if r.entry = 0 ∧ ¬ (∃ t ∈ s.tasks, t.id = r.task ∧ t.«at» = r.place) then s.runs
    else putEntryRun s.runs run) = s.runs
  exact ite_cond_eq_true _ _ (eq_true ⟨he, hn⟩)

/-- **`OpenRunAt` does not read a run where no task stands**: it is keyed by the task's id and the place it stands at. -/
theorem openRunAt_retro {s : State} {r : OpenRun} {run : Run} {rows : List Row}
    (hn : ¬ ∃ u ∈ s.tasks, u.id = r.task ∧ u.«at» = r.place) {u : Task} (hu : u ∈ s.tasks) :
    OpenRunAt (startWrite s r run rows) u ↔ OpenRunAt s u := by
  unfold OpenRunAt
  constructor
  · rintro ⟨o, ho, h1, h2, h3⟩
    rcases List.mem_append.1 ho with ho | ho
    · exact ⟨o, ho, h1, h2, h3⟩
    · rw [List.mem_singleton] at ho
      subst ho
      exact absurd ⟨u, hu, h1.symm, h2.symm⟩ hn
  · rintro ⟨o, ho, h1, h2, h3⟩
    exact ⟨o, List.mem_append_left _ ho, h1, h2, h3⟩

/-- **`ReportOwed` does not read a run where no task stands**, the rows kept: it is keyed by the task's id and the
place it stands at. -/
theorem reportOwed_retro {s : State} {r : OpenRun} {run : Run}
    (hn : ¬ ∃ u ∈ s.tasks, u.id = r.task ∧ u.«at» = r.place) {u : Task} (hu : u ∈ s.tasks) :
    ReportOwed (startWrite s r run s.rows) u ↔ ReportOwed s u := by
  unfold ReportOwed
  constructor
  · rintro ⟨o, ho, h1, h2, h3, h4⟩
    rcases List.mem_append.1 ho with ho | ho
    · exact ⟨o, ho, h1, h2, h3, h4⟩
    · rw [List.mem_singleton] at ho
      subst ho
      exact absurd ⟨u, hu, h1.symm, h2.symm⟩ hn
  · rintro ⟨o, ho, h1, h2, h3, h4⟩
    exact ⟨o, List.mem_append_left _ ho, h1, h2, h3, h4⟩

/-- **A retro start in the workflow is read by no current-run reader** (`EngineWrite.retroStart`'s case (a)): the
merging task stands at its merge, so no task stands at the run's place; the generation's runs are kept; `OpenRunAt` and
`ReportOwed` read of every task what they read before. -/
theorem retroStart_unread {s : State} {r : OpenRun} {run : Run} (hN : (s.tasks.map (·.id)).Nodup)
    (he : r.entry = 0) {t : Task} (ht : t ∈ s.tasks) (hid : t.id = r.task) (hph : phaseAt t = Merging)
    (hp : r.place = 0 ∨ (stepAt t r.place).1.phase = Retro) :
    (¬ ∃ u ∈ s.tasks, u.id = r.task ∧ u.«at» = r.place) ∧ (startWrite s r run s.rows).runs = s.runs ∧
      (∀ u ∈ s.tasks, (OpenRunAt (startWrite s r run s.rows) u ↔ OpenRunAt s u) ∧
        (ReportOwed (startWrite s r run s.rows) u ↔ ReportOwed s u)) := by
  have hn := retro_unstood hN ht hid hph hp
  exact ⟨hn, startWrite_runs he hn, fun u hu => ⟨openRunAt_retro hn hu, reportOwed_retro hn hu⟩⟩

/-- **A retro restart in the workflow is read by no current-run reader** (`EngineWrite.retroRestart` there: place 0,
entry 0, the merging task at its merge): as `retroStart_unread`. -/
theorem retroRestart_unread {s : State} {r : OpenRun} {run : Run} (hN : (s.tasks.map (·.id)).Nodup)
    (hp0 : r.place = 0) (he : r.entry = 0) {t : Task} (ht : t ∈ s.tasks) (hid : t.id = r.task)
    (hph : phaseAt t = Merging) :
    (¬ ∃ u ∈ s.tasks, u.id = r.task ∧ u.«at» = r.place) ∧ (startWrite s r run s.rows).runs = s.runs ∧
      (∀ u ∈ s.tasks, (OpenRunAt (startWrite s r run s.rows) u ↔ OpenRunAt s u) ∧
        (ReportOwed (startWrite s r run s.rows) u ↔ ReportOwed s u)) :=
  retroStart_unread hN he ht hid hph (Or.inl hp0)

/-- **`Progressing` asks nothing of an issue out of the workflow** (`Progress.lean:272-273`). -/
theorem progressing_of_out {reaches : Notice → Prop} {s : State} (hout : s.outOfWorkflow = true) :
    Progressing reaches s :=
  fun h => absurd (hout.symm.trans h) (by decide)

/-- **A retro started after the issue's close adds no move** (`EngineWrite.retroStart`'s case (b), `retro.go:248-268`):
the state it leaves is out of the workflow, where `Progressing` asks nothing. -/
theorem retroStart_out_progressing {reaches : Notice → Prop} {s : State} {r : OpenRun} {run : Run}
    (hout : s.outOfWorkflow = true) : Progressing reaches (startWrite s r run s.rows) :=
  progressing_of_out hout

/-- info: 'ProgressLine.Workflow.Progress.Retro.place_zero_no_step' depends on axioms: [propext] -/
#guard_msgs in #print axioms place_zero_no_step
/-- info: 'ProgressLine.Workflow.Progress.Retro.step_place_ge_one' depends on axioms: [propext] -/
#guard_msgs in #print axioms step_place_ge_one
/-- info: 'ProgressLine.Workflow.Progress.Retro.isStepPlace_ne_zero' depends on axioms: [propext] -/
#guard_msgs in #print axioms isStepPlace_ne_zero
/-- info: 'ProgressLine.Workflow.Progress.Retro.retro_unstood' depends on axioms: [propext, Quot.sound] -/
#guard_msgs in #print axioms retro_unstood
/-- info: 'ProgressLine.Workflow.Progress.Retro.retroStart_unread' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retroStart_unread
/-- info: 'ProgressLine.Workflow.Progress.Retro.retroRestart_unread' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retroRestart_unread
/--
info: 'ProgressLine.Workflow.Progress.Retro.retroStart_out_progressing' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms retroStart_out_progressing

end Retro
end Progress
end Workflow

end ProgressLine
