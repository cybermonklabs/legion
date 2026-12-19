import Cores.Workflow.Witnesses.HeadsRoutes

/-!
# ProgressVersionOverEnded: a version over an ended change before LEGION's rule of 2026-12-19 05:54:34Z

`EngineWrite.replan` here is the copy's version write before the rule (#10082): its premises without `VersionAtWork`,
so a version that adds a task over an issue in verifying is taken in place and started as any other. The route (the
ended state `Witnesses.HeadsRoutes.endedRerun_route` reaches, from a state that keeps `Inv`, `HeadsKept` and
`StartsKept`): the version adds `w`, which needs `b`, done at `""` in the ended change. After the write the state is
neither `HeadsKept` nor ended, so `Heads.factOf_headsKept`'s conclusion fails at the fact's close; and the engine's start
of `w` (`readyJoin`, `startReady` reads no phase) leaves a join that never answers (`joinInputs`: `b`'s head is empty).
`refutes` shows the route. `control`: the copy's `EngineWrite.versionChange` opens the next change instead, marking `b`
carried unmerged; the state it writes keeps `HeadsKept` and `StartsKept`, and `w`, started there, joins as nothing.
-/

namespace Workflow.Faults.ProgressVersionOverEnded

open Workflow Workflow.Progress Workflow.Progress.Heads Workflow.Witnesses.HeadsRoutes

/-- `EngineWrite.replan`'s premises before LEGION's rule of 2026-12-19 05:54:34Z: no `VersionAtWork`. -/
def OldReplan (s : State) (tasks : List Task) (rows : List Row) : Prop :=
  s.lingers = false ∧
    (∀ t ∈ s.tasks, ¬ Unstarted t → ∃ t' ∈ tasks, t' = { t with line := t'.line } ∧ t.line <+: t'.line ∧
      (∀ st ∈ t'.line.drop t.line.length, st.phase = Retro ∨ st.phase = Merging) ∧
      (t'.line ≠ t.line → t.state ≠ TaskPassed)) ∧
    (∀ t' ∈ tasks, (∀ t ∈ s.tasks, t.id = t'.id → Unstarted t) → Unstarted t') ∧
    (tasks.map (·.id)).Nodup ∧ RowsOnLines s tasks rows

instance (s : State) (tasks : List Task) (rows : List Row) : Decidable (OldReplan s tasks rows) := by
  unfold OldReplan; infer_instance

/-- The next change the copy's version opens over `ended`. -/
def changed : State := VersionRules.openChange ended (VersionRules.written ended v2)

/-- `w` started at the change's gate, waiting for its join. -/
def changedJoined : State := joinStart changed 4

/-- **refutes**: from the ended state (which keeps `StartsKept`), the old version write, which meets every premise of the
old `EngineWrite.replan`, leaves a state that keeps `Contract` and is neither `HeadsKept` nor ended (the conclusion of
`Heads.factOf_headsKept` fails); the engine's start of `w` leaves a join that never answers. The copy refuses the write
(`VersionAtWork`). -/
theorem refutes :
    EndedState ended ∧ StartsKept ended ∧ OldReplan ended versionTasks ended.rows ∧
      ¬ VersionAtWork ended versionTasks ∧ Contract afterVersion ∧ ¬ HeadsKept afterVersion ∧
      ¬ EndedState afterVersion ∧ ReadyAt afterVersion 4 ∧ (joined.tasks.getD 4 default).wait = WaitJoin ∧
      (joinInputs joined.tasks (joined.tasks.getD 4 default)).2 = false := by
  refine ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, ?_, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩
  unfold Contract
  refine ⟨?_, ?_, ?_, ⟨rankW, ?_⟩, ?_⟩ <;> decide +kernel

/-- **control**: the copy's version over `ended` opens the next change (`EngineWrite.versionChange`): `b`, done at `""`,
is carried unmerged; the change keeps `HeadsKept` and `StartsKept`, and `w`, started at its gate, joins as nothing,
ready. -/
theorem control :
    EngineWrite ended changed [] [] ∧ (changed.tasks.getD 2 default).endedUnmerged = true ∧ Contract changed ∧
      HeadsKept changed ∧ StartsKept changed ∧ ReadyAt changed 4 ∧
      joinInputs changedJoined.tasks (changedJoined.tasks.getD 4 default) = ([], true) := by
  refine ⟨EngineWrite.versionChange ended v2 (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel), by decide +kernel, ?_,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩
  unfold Contract
  refine ⟨?_, ?_, ?_, ⟨rankW, ?_⟩, ?_⟩ <;> decide +kernel

end Workflow.Faults.ProgressVersionOverEnded
