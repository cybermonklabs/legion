import Cores.Workflow.Faults.SinkMovedReadsDone

/-!
# UnmarkedEndStarts: where the end names no task, a version after it starts its task at the generation that ended

A next change ends with no pull request (`endChange`), and its end names no task the verifying stands over. The loader
then reads the done task that merged as verifying only while its line holds the merge (`SinkMovedReadsDone`). A version
that adds `x` over a child that does not start its change in place is kept while `a` still reads verifying; its write
makes `x` the plan's sink, so `a` reads done, and no task verifies. A later version that changes only `x`'s text is then
taken as at the issue's work: `afterVersion` starts `x` at the generation that ended, its join reading `a`'s empty head,
never ready. Where the end names `a` (`verifyingOver`), `a` reads verifying across both versions, and the later version
starts nothing (`VersionRules.gap_text_only_starts_nothing`).

- `GapRule wr`: over the gap's sequence, the loader's reading of a version's write being `wr`, the later version that
  adds no task is written and starts nothing.
- `gap_rule`: the copy meets it.
- `plant_starts_x`: the probe's run ended; version 2 is kept, and the plant reads `a` done in what it wrote; version 3
  then starts `x` at its first step at generation 4, its join never ready. `refutes`: `gap_rule`'s statement refuses
  the plant.
- `probe_green`: the copy keeps `a` verifying, and version 3 is written with `x` waiting at no act.
- `control`: a version right after the end that keeps `a` the sink is taken alike under both.
-/

namespace Workflow.Faults.UnmarkedEndStarts

open Workflow Workflow.VersionRules Workflow.Faults.SinkMovedReadsDone

/-- The gap's sequence over a reading of a version's write. -/
def GapRule (wr : State → Version → List Task) : Prop :=
  ∀ (s : State) (n : Int64) (v v' : Version), (s.tasks.map (·.id)).Nodup → s.tasks ≠ [] → s.lingers = false →
    s.outOfWorkflow = false → v.number ≠ n → added (endChange s) v ≠ [] →
    (∀ u ∈ (endChange s).tasks, ∃ t ∈ v.tasks, t.id = u.id) → v'.number ≠ v.number →
    added { endChange s with tasks := wr (endChange s) v } v' = [] →
    takeWith wr { s := { endChange s with tasks := wr (endChange s) v }, inForce := v.number, inPlace := false } v' =
      .written { endChange s with tasks := wr { endChange s with tasks := wr (endChange s) v } v' }

/-- The copy meets the gap's rule. -/
theorem gap_rule : GapRule written := fun s n v v' hN hne hl ho hvn ha hk hv'n ha' =>
  (gap_text_only_starts_nothing s n v v' hN hne hl ho hvn ha hk hv'n ha').2.2

/-- What the plant reads of version 2's write over the ended run. -/
def keptUnmarked : State := { endChange working with tasks := writtenSinkMoved (endChange working) version2 }

/-- What the plant's take of version 3 leaves. -/
def startedUnmarked : State := startReady { keptUnmarked with tasks := writtenSinkMoved keptUnmarked version3 }

def xStarted : Task := startedUnmarked.tasks.getD 1 default

/-- **The plant starts `x`**: version 2 is kept while `a` reads verifying, the plant then reads `a` done, and version 3
starts `x` at its first step at generation 4, the generation that ended, waiting for a join that is never ready. -/
theorem plant_starts_x :
    takeWith writtenSinkMoved { s := endChange working, inForce := 1, inPlace := false } version2 = .kept keptUnmarked ∧
      aTaskVerifies keptUnmarked.tasks = false ∧
      takeWith writtenSinkMoved { s := keptUnmarked, inForce := 2, inPlace := false } version3 =
        .written startedUnmarked ∧
      startedUnmarked.generation = 4 ∧ xStarted.«at» = 1 ∧ xStarted.wait = WaitJoin ∧
      joinInputs startedUnmarked.tasks xStarted = ([], false) := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- `gap_rule`'s statement refuses the plant. -/
theorem refutes : ¬ GapRule writtenSinkMoved := by
  intro h
  have e : takeWith writtenSinkMoved { s := keptUnmarked, inForce := 2, inPlace := false } version3 =
      .written { keptUnmarked with tasks := writtenSinkMoved keptUnmarked version3 } :=
    h working 1 version2 version3 (by decide +kernel) (by decide +kernel) rfl rfl (by decide)
      (by decide +kernel) (by decide +kernel) (by decide) (by decide +kernel)
  rw [plant_starts_x.2.2.1] at e
  have hx := congrArg (fun t => match t with | .written s => (s.tasks.getD 1 default).«at» | _ => 0) e
  exact absurd hx (by decide +kernel)

/-- What the copy reads of version 2's write over the ended run. -/
def keptMarked : State := { endChange working with tasks := written (endChange working) version2 }

/-- **Green**: the copy keeps `a` verifying in version 2's write, and version 3 is written with `x` waiting at no act. -/
theorem probe_green :
    take { s := endChange working, inForce := 1, inPlace := false } version2 = .kept keptMarked ∧
      aTaskVerifies keptMarked.tasks = true ∧
      take { s := keptMarked, inForce := 2, inPlace := false } version3 =
        .written { keptMarked with tasks := written keptMarked version3 } ∧
      unstarted ((written keptMarked version3).getD 1 default) = true := by
  refine ⟨?_, ?_, ?_, ?_⟩ <;> decide +kernel

/-- **Control**: a version right after the end that keeps `a` the sink is taken alike under both. -/
theorem control :
    takeWith written { s := endChange working, inForce := 1, inPlace := false } versionKeepsSink =
      takeWith writtenSinkMoved { s := endChange working, inForce := 1, inPlace := false } versionKeepsSink := by
  decide +kernel

/-- info: 'Workflow.Faults.UnmarkedEndStarts.gap_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms gap_rule
/--
info: 'Workflow.Faults.UnmarkedEndStarts.plant_starts_x' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms plant_starts_x
/-- info: 'Workflow.Faults.UnmarkedEndStarts.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.UnmarkedEndStarts.probe_green' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms probe_green
/-- info: 'Workflow.Faults.UnmarkedEndStarts.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.UnmarkedEndStarts
