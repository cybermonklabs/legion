import Cores.Workflow.Witnesses.HeadsRoutes

/-!
# ProgressVersionOverEnded: a version over an ended change before LEGION's rule of 2026-12-19 05:54:34Z

`EngineWrite.replan` here is the copy's version write before the rule (#10082): its premises without `VersionAtWork`,
so a version that adds a task over an issue in verifying is taken in place and started as any other. The route (the
ended state `Witnesses.HeadsRoutes.endedRerun_route` reaches, from a state that keeps `Inv`, `HeadsKept` and
`StartsKept`): the version adds `w`, which needs `b`, done at `""` in the ended change. After the write the state is
still ended (`w` waits at no act, which the ended state admits) but not `HeadsKept`; the engine's start of `w` before
the rule (`readyJoin` on `ReadyAt` alone, `startReady` reads no phase) then leaves a state that is neither `HeadsKept`
nor ended, so `Heads.factOf_headsKept`'s conclusion fails at the fact's close, and `w`'s join never answers
(`joinInputs`: `b`'s head is empty). `refutes` shows the route. `control`: the copy's `EngineWrite.versionChange` opens
the next change instead, marking `b` carried unmerged; the state it writes keeps `HeadsKept` and `StartsKept`, and `w`,
started there, joins as nothing.
-/

namespace Workflow.Faults.ProgressVersionOverEnded

open Workflow Workflow.Progress Workflow.Progress.Heads

/-- The names of `Witnesses.HeadsRoutes` this plant reads, by their full names (`Workflow` holds names that would hide
them). -/
abbrev endedS : State := Witnesses.HeadsRoutes.ended
abbrev versionT : List Task := Witnesses.HeadsRoutes.versionTasks
abbrev afterV : State := Witnesses.HeadsRoutes.afterVersion
abbrev joinedV : State := Witnesses.HeadsRoutes.joined
abbrev v2 : VersionRules.Version := Witnesses.HeadsRoutes.v2
abbrev rankW : String → Nat := Witnesses.HeadsRoutes.rankW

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

/-- The version's text as Go admits it (`EngineWrite.versionChange`'s plan contract, `noImplementer`,
`plan/validate_steps.go:99-108`): its merge task `m`, which implements nothing, needs `a`. The version keeps the started
`m` where it stands (`VersionRules.written`), so the plan it writes is `v2`'s. -/
def v2c : VersionRules.Version :=
  { v2 with tasks := v2.tasks.map fun t => if t.id = "m" then { t with needs := ["a"] } else t }

/-- The next change the copy's version opens over `endedS`. -/
def changed : State := VersionRules.openChange endedS (VersionRules.written endedS v2c)

/-- `w` started at the change's gate, waiting for its join. -/
def changedJoined : State := joinStart changed 4

/-- **refutes**: from the ended state (which keeps `StartsKept`), the old version write, which meets every premise of the
old `EngineWrite.replan`, leaves a state that keeps `Contract`, is ended and not `HeadsKept`, with `w` ready while the
issue verifies; the old engine's start of `w` (on `ReadyAt` alone) leaves a state that is neither `HeadsKept` nor ended
(the conclusion of `Heads.factOf_headsKept` fails), and a join that never answers. The copy refuses the write
(`VersionAtWork`) and the start (`EngineWrite.readyJoin`'s `VersionRules.verifying s = false`). -/
theorem refutes :
    EndedState endedS ∧ StartsKept endedS ∧ OldReplan endedS versionT endedS.rows ∧
      ¬ VersionAtWork endedS versionT ∧ Contract afterV ∧ ¬ HeadsKept afterV ∧ EndedState afterV ∧
      ReadyAt afterV 4 ∧ VersionRules.verifying afterV = true ∧ joinedV = joinStart afterV 4 ∧
      ¬ HeadsKept joinedV ∧ ¬ EndedState joinedV ∧ (joinedV.tasks.getD 4 default).wait = WaitJoin ∧
      (joinInputs joinedV.tasks (joinedV.tasks.getD 4 default)).2 = false := by
  refine ⟨by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel, ?_, by decide +kernel,
    by decide +kernel, by decide +kernel, by decide +kernel, rfl, by decide +kernel, by decide +kernel,
    by decide +kernel, by decide +kernel⟩
  unfold Contract
  refine ⟨?_, ?_, ?_, ⟨rankW, ?_⟩, ?_⟩ <;> decide +kernel

/-- **control**: the copy's version over `ended` opens the next change (`EngineWrite.versionChange`): `b`, done at `""`,
is carried unmerged; the change keeps `HeadsKept` and `StartsKept`, and `w`, started at its gate, joins as nothing,
ready. -/
theorem control :
    EngineWrite endedS changed [] [] ∧ (changed.tasks.getD 2 default).endedUnmerged = true ∧ Contract changed ∧
      HeadsKept changed ∧ StartsKept changed ∧ ReadyAt changed 4 ∧
      joinInputs changedJoined.tasks (changedJoined.tasks.getD 4 default) = ([], true) := by
  refine ⟨EngineWrite.versionChange endedS v2c (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel), by decide +kernel, ?_,
    by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel⟩
  unfold Contract
  refine ⟨?_, ?_, ?_, ⟨rankW, ?_⟩, ?_⟩ <;> decide +kernel

end Workflow.Faults.ProgressVersionOverEnded
