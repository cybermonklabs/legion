import Cores.Workflow.VersionRules

/-!
# SinkMovedReadsDone: a version that moves the plan's sink reads the task the verifying stands over as done

A sink-only loader reads a done task as the one the issue's verifying stands over only while its line holds the merge
(`corerun/workflowcore/line.go`'s `line.state` without the record's name of that task, `verifiesOver`), which only the
line of the plan's one task no task needs holds (`linesOf`). A version that adds `x`, needing the task `a` the verifying
stands over, makes `x` the sink: `a`'s line loses its merge and `a` reads done, so no task verifies while the issue still
does.

- `WrittenRule wr`: every task of the plan in force that reads verifying, which a version's task names, is written
  verifying with its line and place.
- `written_rule`: the copy's `written` meets it (`VersionRules.written_keeps_verifying`).
- `plant_reads_done`: over the probe's ended change, version 2 (which adds `x` as the sink) read by the plant leaves
  `a` done on version 2's line, and no task verifying. `refutes`: `written_rule`'s statement refuses the plant.
- `control`: a version that keeps `a` the sink is read alike under both.
-/

namespace Workflow.Faults.SinkMovedReadsDone

open Workflow Workflow.VersionRules

/-- The plant's reading of a version's task: as `writtenTask`, but a task of the plan in force that reads verifying
reads done, on the version's line, once the version's text of it holds no merge. -/
def writtenTaskSinkMoved (s : State) (t : Task) : Task :=
  match s.tasks.find? (·.id == t.id) with
  | some u =>
    if unstarted u then { u with line := t.line, needs := t.needs }
    else if u.state == TaskVerifying && !merges t then { u with state := TaskDone, line := t.line }
    else u
  | none => { (default : Task) with id := t.id, line := t.line, needs := t.needs, state := TaskRunning }

/-- The plant's reading of a version's write. -/
def writtenSinkMoved (s : State) (v : Version) : List Task :=
  v.tasks.map (writtenTaskSinkMoved s)

/-- The task the verifying stands over kept, over a reading of a version's write. -/
def WrittenRule (wr : State → Version → List Task) : Prop :=
  ∀ (s : State) (v : Version) (t u : Task), t ∈ v.tasks → s.tasks.find? (·.id == t.id) = some u →
    u.state = TaskVerifying → ∃ w ∈ wr s v, w.id = u.id ∧ w.state = TaskVerifying ∧ w.line = u.line ∧ w.«at» = u.«at»

/-- The copy's reading meets the rule. -/
theorem written_rule : WrittenRule written := fun s v t u ht hf hv =>
  ⟨u, (written_keeps_verifying s v t u ht hf hv).2, rfl, hv, rfl, rfl⟩

/-- Version 2's text of `a`. -/
def aText : Task := { (default : Task) with id := "a", line := [implStep, reviewStep] }

/-- **The plant reads `a` done**: over the ended change, version 2 makes `x` the sink, and the plant reads `a` done on
version 2's line, so no task of the plan verifies. -/
theorem plant_reads_done :
    aText ∈ version2.tasks ∧ (endedState (aEnded "")).tasks.find? (·.id == aText.id) = some (aEnded "") ∧
      ((writtenSinkMoved (endedState (aEnded "")) version2).getD 0 default).state = TaskDone ∧
      ((writtenSinkMoved (endedState (aEnded "")) version2).getD 0 default).line = [implStep, reviewStep] ∧
      aTaskVerifies (writtenSinkMoved (endedState (aEnded "")) version2) = false := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- `written_rule`'s statement refuses the plant. -/
theorem refutes : ¬ WrittenRule writtenSinkMoved := by
  intro h
  obtain ⟨w, hw, -, hs, -⟩ :=
    h (endedState (aEnded "")) version2 aText (aEnded "") plant_reads_done.1 plant_reads_done.2.1 rfl
  exact (aTaskVerifies_eq_false.mp plant_reads_done.2.2.2.2) w hw hs

/-- A version that keeps `a` the sink, its text holding the merge. -/
def versionKeepsSink : Version := { number := 2, tasks := [{ aText with line := [implStep, reviewStep, mergeStep] }] }

/-- **Control**: a version that keeps the sink is read alike under both, `a` verifying as it stood. -/
theorem control :
    written (endedState (aEnded "")) versionKeepsSink = writtenSinkMoved (endedState (aEnded "")) versionKeepsSink ∧
      written (endedState (aEnded "")) versionKeepsSink = [aEnded ""] := by
  refine ⟨?_, ?_⟩ <;> decide +kernel

/--
info: 'Workflow.Faults.SinkMovedReadsDone.written_rule' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms written_rule
/--
info: 'Workflow.Faults.SinkMovedReadsDone.plant_reads_done' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms plant_reads_done
/-- info: 'Workflow.Faults.SinkMovedReadsDone.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.SinkMovedReadsDone.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.SinkMovedReadsDone
