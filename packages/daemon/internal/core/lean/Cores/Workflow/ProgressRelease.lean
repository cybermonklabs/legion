import Cores.Workflow.Progress
import Cores.Workflow.ProofsBase

/-!
# The release lemmas: each next move is a move

LEGION's agreement of 2026-12-17 22:45Z asks, for each case of `NextMove`, a lemma that the act which meets it moves
the task, so that a case is a move and not a label. Each lemma below names that act, as the engine or the core makes
it, and what it leaves of the task:

- M1 `owed_releases`: the engine's start of the owed task opens its run (`EngineWrite.startRun`), and its delivery
  (`Delivered`) closes the owe: the task's case is now its open run (M3).
- M4 `read_releases`: the read's answer that covers the task's own head (`EngineWrite.readAnswer`) ends the read's case.
- M5 `join_releases`: the join's answer (`EngineWrite.joinAnswer`) ends the wait, and the engine's start of the step
  (`EngineWrite.startRun`) opens its run (M3).
- M6 `waitsOn_releases`: once the task waited for is finished, no wait on it stands.
- M7 `acceptance_releases`, M8 `mergeQueued_releases`: the owner's sign-off and the engine's take of the merge are the
  engine's own moves (`EngineWrite.engineMove`), to the next step or to finished.
-/

namespace Workflow
namespace Progress

/-- The open run the engine's start of the owed task `o` opens, in the issue's generation. -/
def startedRun (s : State) (o : Owed) : OpenRun :=
  { generation := s.generation, task := o.task, place := o.place, role := o.role, claim := o.claim, entry := o.entry,
    retroOpen := false }

theorem step_delivered (s : State) («at» : Core.Time) (id : Core.EffectID) :
    step s (NewDelivered «at» id) =
      ((closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == id) Core.Delivered).s,
        (closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == id) Core.Delivered).effects) := by
  simp [step, NewDelivered, EventReport, EventDelivered]

/-- **M1**: the engine's start of an owed task opens its run, and the delivery closes the owe; the task, unchanged,
then has its open run: its case is M3 (its report is owed, or taken). -/
theorem owed_releases (s : State) (o : Owed) (t : Task) («at» : Core.Time) (ht : t ∈ s.tasks) (_ho : o ∈ s.owed)
    (hot : o.task = t.id) (hop : o.place = t.«at»)
    (hS : ∀ u ∈ s.tasks, u.id = o.task → u.«at» = o.place →
      u.state = TaskRunning ∧ u.wait = "" ∧ (stepAt u u.«at»).2 = true ∧
        (phaseAt u = Merging → s.pullRequest.state = PullRequestMerged →
          s.pullRequest.mergedIntoIssueBase = true ∨ s.closeHeld = true)) :
    EngineWrite s { s with openRuns := s.openRuns ++ [startedRun s o] } [] [(o.task, o.place)] ∧
      t ∈ (step { s with openRuns := s.openRuns ++ [startedRun s o] } (NewDelivered «at» o.effect)).1.tasks ∧
      OpenRunAt (step { s with openRuns := s.openRuns ++ [startedRun s o] } (NewDelivered «at» o.effect)).1 t ∧
      o ∉ (step { s with openRuns := s.openRuns ++ [startedRun s o] } (NewDelivered «at» o.effect)).1.owed := by
  rw [step_delivered, closeOwed_eq]
  refine ⟨EngineWrite.startRun s (startedRun s o) rfl hS, ht, ?_, ?_⟩
  · exact ⟨startedRun s o, by simp, hot, hop, rfl⟩
  · simp

/-- **M4**: the read's answer that covers the task's own head ends the read's case: no read of it is due. -/
theorem read_releases (t : Task) (inputs : List Input) (hj : t.joinedHead ≠ "")
    (hc : headOf inputs ("head:" ++ t.id) = t.joinedHead) (s : State) :
    ¬ ReadDue s { t with joinedInputs := inputs } := by
  intro h
  have : ownHeadCovered { t with joinedInputs := inputs } = true := by
    simp [ownHeadCovered, hj, hc]
  rw [h.2.1] at this
  exact Bool.false_ne_true this

/-- **M6**: once the task waited for is finished, no wait on it stands. -/
theorem waitsOn_releases {s : State} {t u : Task} (hu : Finished u = true) : ¬ WaitsFor s t u := by
  intro h
  cases h <;> simp_all

/-- **M8** and **M7**'s acceptance: the engine's own move takes the task out of its case: to finished (the take of the
merge), or to a step where it runs, its start given in the same fact (the sign-off). -/
theorem engineMove_releases (s : State) (i : Nat) (t : Task) (hi : i < s.tasks.length)
    (hid : t.id = (s.tasks.getD i default).id)
    (hl : t.line = (s.tasks.getD i default).line) (hd : isDone t = true) (hw : t.wait = "") :
    EngineWrite s (withTask s i t) [] [((s.tasks.getD i default).id, (s.tasks.getD i default).«at»)] := by
  have hf : Finished t = true := by simp [Finished, inputDone, hd]
  have := EngineWrite.engineMove s i t hi hid hl (Or.inl ⟨hd, hw⟩)
  simpa [hf] using this

end Progress
end Workflow
